package core

// HTTP client for an external Byparr / FlareSolverr service.
//
// jacorange used to embed a browser (flaresolverr-go + CloakBrowser/Camoufox +
// Xvfb). That is gone: the challenge is solved by a sidecar container that
// speaks the FlareSolverr v1 protocol, and this file is the whole of jacorange's
// side of it — a JSON POST to /v1, and the response's `solution` unpacked into
// the cookies and User-Agent the HTTP fast path replays.
//
// The protocol is unchanged from FlareSolverr's docs, so any compatible
// implementation works (flaresolverr/FlareSolverr, Byparr, a proxy in front of
// either):
//
//	request : {"cmd":"request.get","url":"...","maxTimeout":90000}
//	          {"cmd":"request.post","url":"...","postData":"...","maxTimeout":90000}
//	response: {"status":"ok","message":"...","solution":{
//	             "url":"...","status":200,"response":"<html>",
//	             "userAgent":"...","cookies":[{"name":"cf_clearance",...}]}}

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"jacorange/app"
)

// V1Cookie is one cookie in the FlareSolverr request/response schema.
type V1Cookie struct {
	Name  string `json:"name"`
	Value string `json:"value"`
	// Domain is deliberately left empty on requests: the service fills it in
	// from the URL being navigated, which is the domain we are solving for.
	Domain   string `json:"domain,omitempty"`
	Path     string `json:"path,omitempty"`
	Secure   bool   `json:"secure,omitempty"`
	HTTPOnly bool   `json:"httpOnly,omitempty"`
}

// V1Request is the body of a POST to /v1.
type V1Request struct {
	Cmd        string `json:"cmd"`
	URL        string `json:"url,omitempty"`
	MaxTimeout int    `json:"maxTimeout,omitempty"`
	// PostData carries the urlencoded form body for request.post.
	PostData string `json:"postData,omitempty"`
	// WaitInSeconds is honoured by FlareSolverr; implementations that ignore it
	// simply solve faster.
	WaitInSeconds int `json:"waitInSeconds,omitempty"`
	// Session reuses a browser session/server-side jar. Services that do not
	// support sessions reject the field — see byparrClient.V1 for the retry.
	Session string     `json:"session,omitempty"`
	Cookies []V1Cookie `json:"cookies,omitempty"`
}

// V1Solution is a solved page.
type V1Solution struct {
	URL       string     `json:"url"`
	Status    int        `json:"status"`
	Response  string     `json:"response"`
	UserAgent string     `json:"userAgent"`
	Cookies   []V1Cookie `json:"cookies"`
	// TurnstileToken is not part of stock FlareSolverr; Byparr-derived images
	// sometimes return it, and reading it costs nothing when absent.
	TurnstileToken string `json:"turnstileToken"`
}

// V1Response is the envelope /v1 answers with.
type V1Response struct {
	Status   string      `json:"status"`
	Message  string      `json:"message"`
	Solution *V1Solution `json:"solution"`
	Version  string      `json:"version,omitempty"`
	// StartTimestamp/EndTimestamp/User-Agent are informational.
	StartTimestamp int64 `json:"startTimestamp,omitempty"`
	EndTimestamp   int64 `json:"endTimestamp,omitempty"`
}

// byparrClient talks to the external solving service.
type byparrClient struct {
	endpoint   string
	maxTimeout int
	http       *http.Client
	// sessionsDisabled is raised when the service rejects the `session` field:
	// Byparr implements a subset of the protocol and answers an error instead
	// of ignoring it. From then on every request goes out stateless.
	sessionsDisabled atomic.Bool
}

func newByparrClient(cfg app.FlareSolverrSettings) *byparrClient {
	c := &byparrClient{
		endpoint:   normalizeV1Endpoint(cfg.URL),
		maxTimeout: cfg.MaxTimeout,
		// The service holds the request open for the whole solve, so the
		// client timeout has to sit above maxTimeout rather than below it.
		http: &http.Client{Timeout: 0},
	}
	if c.maxTimeout <= 0 {
		c.maxTimeout = app.DefaultFlareSolverrMaxTimeout
	}
	return c
}

// normalizeV1Endpoint accepts both a bare host and a full /v1 URL, since both
// spellings are common in compose files and docs.
func normalizeV1Endpoint(raw string) string {
	u := strings.TrimSpace(raw)
	if u == "" {
		u = app.DefaultFlareSolverrURL
	}
	u = strings.TrimRight(u, "/")
	if strings.HasSuffix(u, "/v1") {
		return u
	}
	return u + "/v1"
}

// V1 sends one protocol command and returns the decoded envelope.
//
// A transport or decoding failure is reported the same way a service-side
// failure is — as a V1Response with Status "error" — so every caller keeps its
// single `resp.Status != "ok"` check instead of growing a second error path.
func (c *byparrClient) V1(ctx context.Context, req *V1Request) (*V1Response, error) {
	resp, err := c.v1(ctx, req)
	// A service that does not implement sessions answers an error mentioning
	// it. Retry once without the field and stop sending it from then on: the
	// alternative is every CF-gated tracker failing on a protocol detail that
	// buys nothing but a warm browser on the other side.
	if err == nil && resp != nil && resp.Status != "ok" && req.Session != "" &&
		strings.Contains(strings.ToLower(resp.Message), "session") {
		log.Printf("flaresolverr: %s rejected the session field (%s) — retrying stateless",
			c.endpoint, firstLine(resp.Message))
		c.sessionsDisabled.Store(true)
		retry := *req
		retry.Session = ""
		return c.v1(ctx, &retry)
	}
	return resp, err
}

func (c *byparrClient) v1(ctx context.Context, req *V1Request) (*V1Response, error) {
	if c.sessionsDisabled.Load() {
		req.Session = ""
	}
	if req.MaxTimeout <= 0 {
		req.MaxTimeout = c.maxTimeout
	}
	body, err := json.Marshal(req)
	if err != nil {
		return errorResponse("encode request: " + err.Error()), err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return errorResponse("build request: " + err.Error()), err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")

	started := time.Now()
	httpResp, err := c.http.Do(httpReq)
	if err != nil {
		// A cancelled ctx is the caller giving up, which is worth telling
		// apart from the service being unreachable.
		msg := "unreachable"
		if ctx.Err() != nil {
			msg = "timeout"
		}
		return errorResponse(fmt.Sprintf("%s at %s after %s: %v", msg, c.endpoint, time.Since(started).Round(time.Millisecond), err)), err
	}
	defer httpResp.Body.Close()

	raw, readErr := readLimitedBody(httpResp.Body, 32<<20, "flaresolverr response")
	if readErr != nil {
		return errorResponse(fmt.Sprintf("read response from %s: %v", c.endpoint, readErr)), readErr
	}
	if httpResp.StatusCode != http.StatusOK {
		return errorResponse(fmt.Sprintf("%s answered HTTP %d: %s", c.endpoint, httpResp.StatusCode, truncateForLog(string(raw), 200))), nil
	}

	var out V1Response
	if err := json.Unmarshal(raw, &out); err != nil {
		return errorResponse(fmt.Sprintf("decode response from %s: %v (body: %s)", c.endpoint, err, truncateForLog(string(raw), 200))), nil
	}
	if out.Status == "" {
		out.Status = "error"
		out.Message = "response carried no status: " + truncateForLog(string(raw), 200)
	}
	log.Printf("flaresolverr: %s cmd=%s url=%s → %s in %s",
		c.endpoint, req.Cmd, truncateForLog(req.URL, 120), out.Status, time.Since(started).Round(time.Millisecond))
	return &out, nil
}

// readLimitedBody reads a response body with an explicit overflow error
// rather than silently truncating at the limit.
func readLimitedBody(r io.Reader, limit int64, label string) ([]byte, error) {
	if limit < 0 {
		return nil, fmt.Errorf("%s: invalid limit %d", label, limit)
	}
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%s exceeds the %d-byte limit", label, limit)
	}
	return b, nil
}

// errorResponse builds the synthetic envelope described on V1.
func errorResponse(msg string) *V1Response {
	return &V1Response{Status: "error", Message: msg}
}

func firstLine(s string) string {
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	return s
}

func truncateForLog(s string, n int) string {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\n", " "), "\r", " ")
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
