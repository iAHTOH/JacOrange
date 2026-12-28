package korsars

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"jacorange/app"
	"jacorange/core"
)

type korsarsAuthStub struct {
	srv        *httptest.Server
	loginPosts atomic.Int32
	pages      atomic.Int32
}

func newKorsarsAuthStub(t *testing.T) (*korsarsAuthStub, *Parser) {
	t.Helper()
	core.SetSessionStoreDir(t.TempDir())
	stub := &korsarsAuthStub{}
	loginForm := []byte(`<form action="/login.php"><input name="login_username"></form>`)
	mux := http.NewServeMux()
	mux.HandleFunc("/login.php", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			_, _ = w.Write(loginForm)
			return
		}
		stub.loginPosts.Add(1)
		http.SetCookie(w, &http.Cookie{Name: "bb_data", Value: "ok", Path: "/"})
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/viewforum.php", func(w http.ResponseWriter, r *http.Request) {
		stub.pages.Add(1)
		if !strings.Contains(r.Header.Get("Cookie"), "bb_data=ok") {
			_, _ = w.Write(loginForm)
			return
		}
		_, _ = w.Write([]byte(`<html><body></body></html>`))
	})
	stub.srv = httptest.NewServer(mux)
	t.Cleanup(stub.srv.Close)

	cfg := app.DefaultConfig()
	cfg.Korsars.Host = stub.srv.URL
	cfg.Korsars.Login = app.LoginSettings{U: "user", P: "pass"}
	cfg.Korsars.FetchMode = "standard"
	return stub, New(cfg, nil, t.TempDir())
}

// The local timestamp is informational: a saved session stays usable until
// korsars itself rejects it by serving the login form.
func TestSavedSessionIsNotExpiredByLocalTTL(t *testing.T) {
	dir := t.TempDir()
	core.SetSessionStoreDir(dir)
	old := time.Now().Add(-72 * time.Hour).Unix()
	raw := fmt.Sprintf(`{"domain":"example.test","auth_cookie":"bb_data=still-valid","auth_saved_at":%d}`, old)
	if err := os.WriteFile(filepath.Join(dir, "example.test.json"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := app.DefaultConfig()
	cfg.Korsars.Host = "https://example.test"
	p := New(cfg, nil, t.TempDir())
	if got := p.getCookie(); got != "bb_data=still-valid" {
		t.Fatalf("getCookie = %q, want the saved session regardless of age", got)
	}
}

func TestLoginFormReauthenticatesAndRetriesPage(t *testing.T) {
	stub, p := newKorsarsAuthStub(t)
	p.cookieMu.Lock()
	p.cookie = "bb_data=dead"
	p.cookieT = time.Now().Add(-72 * time.Hour)
	p.cookieMu.Unlock()

	if _, err := p.parsePage(context.Background(), "22", 0); err != nil {
		t.Fatalf("parsePage: %v", err)
	}
	if got := stub.loginPosts.Load(); got != 1 {
		t.Errorf("login POSTs = %d, want 1", got)
	}
	if got := stub.pages.Load(); got != 2 {
		t.Errorf("page fetches = %d, want 2 (login form + retry)", got)
	}
	if got := p.getCookie(); !strings.Contains(got, "bb_data=ok") {
		t.Errorf("cookie after re-login = %q, want fresh bb_data", got)
	}
}
