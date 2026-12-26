package core

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"jacorange/app"
)

func TestReadLimitedBodyReportsOverflow(t *testing.T) {
	if _, err := readLimitedBody(strings.NewReader("12345"), 4, "test"); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("err = %v, want limit error", err)
	}
	got, err := readLimitedBody(strings.NewReader("1234"), 4, "test")
	if err != nil || string(got) != "1234" {
		t.Fatalf("exact-limit read = %q, %v", got, err)
	}
}

func TestCallFlareV1HandlesErrorsWithoutPanicking(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{"missing solution", `{"status":"ok"}`, "no solution returned"},
		{"error status", `{"status":"error","message":"boom"}`, "boom"},
		{"invalid json", `not-json`, "decode response"},
		{"empty envelope", `{}`, "no status"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			svc := newByparrClient(app.FlareSolverrSettings{URL: srv.URL, MaxTimeout: 1000})
			resp, err := callFlareV1(context.Background(), svc, &V1Request{Cmd: "request.get", URL: "https://example.org/"})
			if err == nil {
				t.Fatalf("callFlareV1 succeeded with resp=%+v", resp)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want containing %q", err, tc.want)
			}
		})
	}

	// A transport failure must also come back as an error, never a nil
	// dereference.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close()
	svc := newByparrClient(app.FlareSolverrSettings{URL: url, MaxTimeout: 1000})
	if _, err := callFlareV1(context.Background(), svc, &V1Request{Cmd: "request.get", URL: "https://example.org/"}); err == nil {
		t.Fatal("transport failure reported success")
	}
	if _, err := callFlareV1(context.Background(), nil, &V1Request{}); err == nil {
		t.Fatal("nil client reported success")
	}
}

func TestSolveFlarePropagatesParentContext(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)

	prev := currentFlareConfig()
	InitFlareService(app.FlareSolverrSettings{Enable: true, URL: srv.URL, MaxTimeout: 5000})
	defer InitFlareService(prev)

	f := NewFetcher(app.DefaultConfig())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, _, err := f.solveFlare(ctx, "https://ctx-cancel.invalid/page", "ctx-cancel.invalid", "", false, false)
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("solveFlare never reached the solver")
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("solveFlare returned success after parent cancellation")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("solveFlare ignored parent context cancellation")
	}
}

func TestFetchViaFlarePropagatesParentContext(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)

	prev := currentFlareConfig()
	InitFlareService(app.FlareSolverrSettings{Enable: true, URL: srv.URL, MaxTimeout: 5000})
	defer InitFlareService(prev)

	const domain = "via-flare-cancel.invalid"
	markChallengeSeen(domain)
	defer clearChallengeSeen(domain)

	f := NewFetcher(app.DefaultConfig())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := f.fetchViaFlare(ctx, "https://"+domain+"/page", "", nil, FetchProfile{})
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("fetchViaFlare never reached the solver")
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("fetchViaFlare returned success after parent cancellation")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("fetchViaFlare ignored parent context cancellation")
	}
}
