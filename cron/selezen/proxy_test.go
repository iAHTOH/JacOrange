package selezen

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"jacorange/app"
	"jacorange/core"
)

func connectProxy(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT only", http.StatusMethodNotAllowed)
			return
		}
		up, err := net.Dial("tcp", r.Host)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer up.Close()
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = conn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
		done := make(chan struct{})
		go func() {
			_, _ = io.Copy(up, conn)
			close(done)
		}()
		_, _ = io.Copy(conn, up)
		<-done
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func TestLoginUsesConfiguredGlobalProxy(t *testing.T) {
	core.SetSessionStoreDir(t.TempDir())
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "PHPSESSID", Value: "proxied-session", Path: "/"})
		w.WriteHeader(http.StatusFound)
		_, _ = w.Write([]byte("redirect"))
	}))
	defer target.Close()
	proxy, hits := connectProxy(t)

	cfg := app.DefaultConfig()
	cfg.Selezen.Host = target.URL
	cfg.Selezen.Login = app.LoginSettings{U: "user", P: "secret"}
	cfg.GlobalProxy = []app.ProxySettings{{
		Pattern: regexp.QuoteMeta(target.URL),
		List:    []string{proxy.URL},
	}}
	p := New(cfg, nil, t.TempDir())
	cookie, err := p.takeLogin(context.Background())
	if err != nil {
		t.Fatalf("takeLogin: %v", err)
	}
	if !strings.Contains(cookie, "PHPSESSID=proxied-session") {
		t.Fatalf("cookie = %q, want session from proxied response", cookie)
	}
	if hits.Load() == 0 {
		t.Fatal("selezen login bypassed the configured global proxy")
	}
}
