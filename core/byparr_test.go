package core

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"jacorange/app"
)

// The wire format is the whole contract with the sidecar: if the field names
// drift, every CF-gated tracker stops working while the code still compiles.
func TestByparrRequestCarriesTheFlareSolverrFields(t *testing.T) {
	for _, tc := range []struct {
		given string
		want  string
	}{
		{"http://flaresolverr:8191", "http://flaresolverr:8191/v1"},
		{"http://flaresolverr:8191/", "http://flaresolverr:8191/v1"},
		{"http://flaresolverr:8191/v1", "http://flaresolverr:8191/v1"},
		{"http://10.16.88.3:8191/v1/", "http://10.16.88.3:8191/v1"},
		{"", app.DefaultFlareSolverrURL},
	} {
		if got := normalizeV1Endpoint(tc.given); got != tc.want {
			t.Errorf("normalizeV1Endpoint(%q) = %q, want %q", tc.given, got, tc.want)
		}
	}

	var got V1Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		if ct := r.Header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("content-type = %q", ct)
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode body: %v", err)
		}
		_, _ = w.Write([]byte(`{"status":"ok","message":"Challenge solved!",` +
			`"solution":{"url":"https://example.org/","status":200,"response":"<html>ok</html>",` +
			`"userAgent":"Mozilla/5.0 (X11; Linux x86_64) Firefox/159.0",` +
			`"cookies":[{"name":"cf_clearance","value":"abc","domain":".example.org"}]}}`))
	}))
	defer srv.Close()

	c := newByparrClient(app.FlareSolverrSettings{Enable: true, URL: srv.URL, MaxTimeout: 45000})
	resp, err := c.V1(context.Background(), &V1Request{
		Cmd:           "request.get",
		URL:           "https://example.org/forum",
		WaitInSeconds: 3,
		Session:       flareSharedSessionID,
		Cookies:       []V1Cookie{{Name: "bb_guid", Value: "1"}},
	})
	if err != nil {
		t.Fatalf("V1: %v", err)
	}
	if got.Cmd != "request.get" || got.URL != "https://example.org/forum" {
		t.Errorf("request = %+v", got)
	}
	if got.MaxTimeout != 45000 {
		t.Errorf("maxTimeout = %d, want the configured 45000", got.MaxTimeout)
	}
	if len(got.Cookies) != 1 || got.Cookies[0].Name != "bb_guid" {
		t.Errorf("cookies handed over = %+v", got.Cookies)
	}
	if resp.Status != "ok" || resp.Solution == nil {
		t.Fatalf("response = %+v", resp)
	}
	if resp.Solution.Status != 200 || resp.Solution.Response != "<html>ok</html>" {
		t.Errorf("solution = %+v", resp.Solution)
	}
	if !strings.Contains(resp.Solution.UserAgent, "Firefox/159") {
		t.Errorf("userAgent = %q", resp.Solution.UserAgent)
	}
	if len(resp.Solution.Cookies) != 1 || resp.Solution.Cookies[0].Name != "cf_clearance" {
		t.Errorf("solution cookies = %+v", resp.Solution.Cookies)
	}
}

// A service that does not implement sessions answers an error mentioning it.
// That must not sink the solve: the request is retried without the field, and
// the field is not sent again afterwards.
func TestByparrRetriesStatelessWhenTheServiceRejectsSessions(t *testing.T) {
	var bodies []V1Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req V1Request
		_ = json.NewDecoder(r.Body).Decode(&req)
		bodies = append(bodies, req)
		if req.Session != "" {
			_, _ = w.Write([]byte(`{"status":"error","message":"unsupported session parameter"}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"ok","solution":{"status":200,"response":"ok","cookies":[]}}`))
	}))
	defer srv.Close()

	c := newByparrClient(app.FlareSolverrSettings{Enable: true, URL: srv.URL})
	for i := 0; i < 2; i++ {
		resp, err := c.V1(context.Background(), &V1Request{
			Cmd:     "request.get",
			URL:     "https://example.org/",
			Session: flareSharedSessionID,
		})
		if err != nil || resp.Status != "ok" {
			t.Fatalf("solve %d: status=%v err=%v", i, resp, err)
		}
	}
	// 1: session sent, rejected. 2: retried stateless. 3: second call already
	// knows not to send it.
	if len(bodies) != 3 {
		t.Fatalf("sent %d requests, want 3", len(bodies))
	}
	if bodies[0].Session == "" {
		t.Error("first request did not try the session at all")
	}
	if bodies[1].Session != "" || bodies[2].Session != "" {
		t.Errorf("session still sent after rejection: %+v", bodies[1:])
	}
}

// A dead or unreachable service is reported the way the callers already
// understand — a V1Response with status "error" — so none of them needs a
// second error path.
func TestByparrUnreachableServiceIsAnErrorEnvelope(t *testing.T) {
	c := newByparrClient(app.FlareSolverrSettings{Enable: true, URL: "http://127.0.0.1:1"})
	resp, _ := c.V1(context.Background(), &V1Request{Cmd: "request.get", URL: "https://example.org/"})
	if resp == nil || resp.Status != "error" {
		t.Fatalf("resp = %+v, want a status=error envelope", resp)
	}
	if !strings.Contains(resp.Message, "unreachable") {
		t.Errorf("message = %q, want it to name the unreachable endpoint", resp.Message)
	}
}

// The default timeout must survive an unset config, or a request would go out
// with maxTimeout 0 and a service that honours it would answer immediately.
func TestByparrMaxTimeoutFallsBackToTheDefault(t *testing.T) {
	c := newByparrClient(app.FlareSolverrSettings{Enable: true, URL: "http://x"})
	if c.maxTimeout != app.DefaultFlareSolverrMaxTimeout {
		t.Errorf("maxTimeout = %d, want %d", c.maxTimeout, app.DefaultFlareSolverrMaxTimeout)
	}
}
