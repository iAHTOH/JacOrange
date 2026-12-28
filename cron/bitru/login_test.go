package bitru

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"jacorange/app"
	"jacorange/core"
	"jacorange/internal/teststore"
)

const bitruTorrentFixture = "d8:announce31:http://tracker.example/announce4:infod6:lengthi1024e4:name4:Test12:piece lengthi16384eee"

// Bitru has a takelogin.php form; without posting it the cookie only carries
// the guest clearance and downloads are throttled or rejected. The parser used
// to ignore Bitru.Login completely.
func TestParseLogsInAndDownloadsWithSession(t *testing.T) {
	core.SetSessionStoreDir(t.TempDir())
	oldGap := bitruRequestGap
	bitruRequestGap = 0
	t.Cleanup(func() { bitruRequestGap = oldGap })
	var loginPosts, authDownloads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/takelogin.php":
			if r.Method != http.MethodPost {
				t.Errorf("login method = %s, want POST", r.Method)
			}
			_ = r.ParseForm()
			if r.Form.Get("login") != "user@example.test" || r.Form.Get("password") != "secret" || r.Form.Get("remember") != "1" {
				t.Errorf("login form = %v", r.Form)
			}
			loginPosts.Add(1)
			http.SetCookie(w, &http.Cookie{Name: "uid", Value: "77", Path: "/"})
			http.SetCookie(w, &http.Cookie{Name: "pass", Value: "session-token", Path: "/"})
			http.Redirect(w, r, "/", http.StatusFound)
		case "/browse.php":
			if r.URL.Query().Get("tmp") != "movie" {
				_, _ = w.Write([]byte(`<html><body><div id="logo"></div></body></html>`))
				return
			}
			_, _ = w.Write([]byte(`<html><body><div id="logo"></div>
<div class="b-title">
  <a href="details.php?id=123">x</a>
  <div class="it-title">Фильм / Film (2024)</div>
  <span class="b-seeders">5</span><span class="b-leechers">1</span>
  <td title="Размер">1.5 GB</td>
  <div class="ellips"><span>28 Декабря 2026 в 12:00 от <a href="#">uploader</a></span></div>
</div></body></html>`))
		case "/download.php":
			ck := r.Header.Get("Cookie")
			if !strings.Contains(ck, "uid=77") || !strings.Contains(ck, "pass=session-token") {
				t.Errorf("download cookie = %q, want logged-in session", core.CookieNames(ck))
				w.WriteHeader(http.StatusForbidden)
				return
			}
			authDownloads.Add(1)
			_, _ = w.Write([]byte(bitruTorrentFixture))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfg := app.DefaultConfig()
	cfg.Bitru.Host = srv.URL
	cfg.Bitru.FetchMode = "standard"
	cfg.Bitru.Login.U = "user@example.test"
	cfg.Bitru.Login.P = "secret"
	db := teststore.New(cfg, t.TempDir())
	p := New(cfg, db, t.TempDir())

	res, err := p.Parse(context.Background(), 1)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if res.Added != 1 || res.Failed != 0 {
		t.Fatalf("result = %+v, want one added row and no failures", res)
	}
	if loginPosts.Load() != 1 {
		t.Errorf("login POSTs = %d, want 1", loginPosts.Load())
	}
	if authDownloads.Load() != 1 {
		t.Errorf("authenticated downloads = %d, want 1", authDownloads.Load())
	}

	// A second run in the same process reuses the established session.
	if _, err := p.Parse(context.Background(), 1); err != nil {
		t.Fatalf("second Parse: %v", err)
	}
	if loginPosts.Load() != 1 {
		t.Errorf("login POSTs after second run = %d, want 1", loginPosts.Load())
	}
}

// Bitru refuses too-rapid downloads with HTTP 404 and a Russian "Чуть
// помедленнее!" page. That is a wait, not a broken torrent: retry the same
// download after a pause instead of dropping the row as failed.
func TestDownloadRetriesBitruSlowPage(t *testing.T) {
	core.SetSessionStoreDir(t.TempDir())
	oldGap, oldRetry := bitruRequestGap, bitruRateLimitRetry
	bitruRequestGap, bitruRateLimitRetry = 0, time.Millisecond
	t.Cleanup(func() { bitruRequestGap, bitruRateLimitRetry = oldGap, oldRetry })

	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) < 3 {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`<html><body><title>Ошибка - bitru.org</title>Чуть помедленнее!</body></html>`))
			return
		}
		_, _ = w.Write([]byte(bitruTorrentFixture))
	}))
	defer srv.Close()

	cfg := app.DefaultConfig()
	cfg.Bitru.Host = srv.URL
	cfg.Bitru.FetchMode = "standard"
	p := &Parser{Config: cfg, Fetcher: core.NewFetcher(cfg)}
	data, err := p.download(context.Background(), srv.URL+"/download.php?id=200", srv.URL+"/details.php?id=200")
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	if string(data) != bitruTorrentFixture {
		t.Fatalf("download returned %q", data)
	}
	if attempts.Load() != 3 {
		t.Errorf("attempts = %d, want 3", attempts.Load())
	}
}

// A rejected login must be reported, not treated as an anonymous success.
func TestLoginRejectsMissingSessionCookies(t *testing.T) {
	core.SetSessionStoreDir(t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/login.php?err=1", http.StatusFound)
	}))
	defer srv.Close()
	cfg := app.DefaultConfig()
	cfg.Bitru.Host = srv.URL
	cfg.Bitru.FetchMode = "standard"
	cfg.Bitru.Login.U = "user"
	cfg.Bitru.Login.P = "wrong"
	p := New(cfg, nil, t.TempDir())
	if err := p.ensureLogin(context.Background()); err == nil {
		t.Fatal("ensureLogin succeeded without uid/pass cookies")
	}
}
