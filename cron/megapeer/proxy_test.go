package megapeer

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sync/atomic"
	"testing"

	"jacorange/app"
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

func TestDownloadMagnetUsesConfiguredGlobalProxy(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<a href="magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567">m</a>`))
	}))
	defer target.Close()
	proxy, hits := connectProxy(t)

	cfg := app.DefaultConfig()
	cfg.Megapeer.Host = target.URL
	cfg.GlobalProxy = []app.ProxySettings{{
		Pattern: regexp.QuoteMeta(target.URL),
		List:    []string{proxy.URL},
	}}
	p := New(cfg, nil)
	magnet, err := p.downloadMagnet(context.Background(), target.URL+"/torrent/1")
	if err != nil {
		t.Fatalf("downloadMagnet: %v", err)
	}
	if magnet == "" {
		t.Fatal("empty magnet from proxied response")
	}
	if hits.Load() == 0 {
		t.Fatal("megapeer fetch bypassed the configured global proxy")
	}
}
