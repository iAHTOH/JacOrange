package rutracker

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"jacorange/app"
	"jacorange/core"
)

// The search results page (tracker.php?nm=) shares no markup with the forum
// listing the sweep walks — different row class, no torTopic link, the forum
// named in the row itself and a unix timestamp for the added date. This
// fixture is a real search page: if the extractors drift, an on-demand search
// silently answers with nothing.
func TestParseSearchRowsFromRealPage(t *testing.T) {
	b, err := os.ReadFile("testdata/search_page.html")
	if err != nil {
		t.Skipf("no fixture: %v", err)
	}
	items := parseSearchRows(string(b), "https://rutracker.org")
	if len(items) == 0 {
		t.Fatal("no rows parsed from a real search page")
	}
	for _, it := range items {
		types, _ := it["types"].([]string)
		if len(types) == 0 {
			t.Errorf("row without types: %v", it["title"])
		}
		if strings.TrimSpace(asString(it["url"])) == "" {
			t.Errorf("row without url: %v", it["title"])
		}
		if !strings.Contains(asString(it["url"]), "viewtopic.php?t=") {
			t.Errorf("url is not a topic link: %v", it["url"])
		}
		if strings.TrimSpace(asString(it["name"])) == "" {
			t.Errorf("row without name: %v", it["title"])
		}
		if strings.TrimSpace(asString(it["sizeName"])) == "" {
			t.Errorf("row without size: %v", it["title"])
		}
		if strings.Contains(asString(it["sizeName"]), "&nbsp;") || strings.Contains(asString(it["sizeName"]), "↓") {
			t.Errorf("size kept its markup: %q", it["sizeName"])
		}
		if asString(it["createTime"]) == "" {
			t.Errorf("row without createTime: %v", it["title"])
		}
	}
}

// A search row names its forum, which is a category id — the type list and the
// title rules are keyed on it, so the row must be typed from the forum and not
// from a guess.
func TestQuickSearchCatUsesTheForumFromTheRow(t *testing.T) {
	if got := quickSearchCat("1950", "Микки 17 / Mickey 17 (Пон Джун-хо) [2025, США, WEB-DLRip]"); got != "1950" {
		t.Errorf("quickSearchCat = %s, want the row's own forum 1950", got)
	}
	if got := quickSearchCat("", "Пацаны [S03] (2022) WEB-DL"); got != liveSearchSerialCat {
		t.Errorf("a season marker should fall back to the serial category, got %s", got)
	}
	if got := quickSearchCat("", "Дюна / Dune (2021) BDRip"); got != liveSearchMovieCat {
		t.Errorf("a plain title should fall back to the movie category, got %s", got)
	}
}

type rutrackerAuthStub struct {
	srv         *httptest.Server
	loginPosts  atomic.Int32
	searchCalls atomic.Int32
	searchAuth  atomic.Bool
}

func newRutrackerAuthStub(t *testing.T) (*rutrackerAuthStub, *Parser) {
	t.Helper()
	core.SetSessionStoreDir(t.TempDir())
	stub := &rutrackerAuthStub{}
	loginForm := []byte(`<form action="/forum/login.php"><input name="login_username"></form>`)
	mux := http.NewServeMux()
	mux.HandleFunc("/forum/login.php", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			_, _ = w.Write(loginForm)
			return
		}
		stub.loginPosts.Add(1)
		http.SetCookie(w, &http.Cookie{Name: "bb_session", Value: "ok", Path: "/"})
		http.Redirect(w, r, "/forum/index.php", http.StatusFound)
	})
	mux.HandleFunc("/forum/tracker.php", func(w http.ResponseWriter, r *http.Request) {
		stub.searchCalls.Add(1)
		if !strings.Contains(r.Header.Get("Cookie"), "bb_session=ok") {
			_, _ = w.Write(loginForm)
			return
		}
		stub.searchAuth.Store(true)
		_, _ = w.Write([]byte(`<html><head><title>Поиск</title></head><body></body></html>`))
	})
	stub.srv = httptest.NewServer(mux)
	t.Cleanup(stub.srv.Close)

	cfg := app.DefaultConfig()
	cfg.Rutracker.Host = stub.srv.URL
	cfg.Rutracker.Login = app.LoginSettings{U: "user", P: "pass"}
	cfg.Rutracker.FetchMode = "standard"
	return stub, New(cfg, nil, t.TempDir())
}

// Live search used to fetch the search page with an empty cookie and return
// "not authorized" without ever trying to log in. A Lampa query must establish
// the session first, just like the cron entrypoints do.
func TestQuickSearchLogsInBeforeSearch(t *testing.T) {
	stub, p := newRutrackerAuthStub(t)
	if _, err := p.QuickSearch(context.Background(), "Джуманджи: Великий побег"); err != nil {
		t.Fatalf("QuickSearch: %v", err)
	}
	if got := stub.loginPosts.Load(); got != 1 {
		t.Errorf("login POSTs = %d, want 1", got)
	}
	if !stub.searchAuth.Load() {
		t.Error("search page was requested without the newly established session")
	}
}

// A saved cookie can expire server-side at any time. QuickSearch accepts the
// old cached session until the tracker rejects it, then drops it, logs in again
// and retries the search page.
func TestQuickSearchReauthenticatesAfterLoginForm(t *testing.T) {
	stub, p := newRutrackerAuthStub(t)
	p.cookieMu.Lock()
	p.cookie = "bb_session=dead"
	p.cookieT = time.Now().Add(-72 * time.Hour)
	p.cookieMu.Unlock()

	if _, err := p.QuickSearch(context.Background(), "Джуманджи: Великий побег"); err != nil {
		t.Fatalf("QuickSearch: %v", err)
	}
	if got := stub.loginPosts.Load(); got != 1 {
		t.Errorf("login POSTs = %d, want 1 after the dead session", got)
	}
	if got := stub.searchCalls.Load(); got != 2 {
		t.Errorf("search page requests = %d, want 2 (failed + retry)", got)
	}
	if !stub.searchAuth.Load() {
		t.Error("retry did not use the fresh session")
	}
}

func TestNewLoadsSavedSessionRegardlessOfAge(t *testing.T) {
	dir := t.TempDir()
	core.SetSessionStoreDir(dir)
	old := time.Now().Add(-72 * time.Hour).Unix()
	raw := fmt.Sprintf(`{"domain":"example.test","auth_cookie":"bb_session=old","auth_saved_at":%d}`, old)
	if err := os.WriteFile(filepath.Join(dir, "example.test.json"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := app.DefaultConfig()
	cfg.Rutracker.Host = "https://example.test"
	p := New(cfg, nil, t.TempDir())
	if got := p.getCookie(); got != "bb_session=old" {
		t.Fatalf("getCookie = %q, want the saved session even when its timestamp is old", got)
	}
}

func TestConcurrentEnsureLoginPostsOnce(t *testing.T) {
	stub, p := newRutrackerAuthStub(t)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := p.ensureLogin(context.Background()); err != nil {
				t.Errorf("ensureLogin: %v", err)
			}
		}()
	}
	wg.Wait()
	if got := stub.loginPosts.Load(); got != 1 {
		t.Errorf("login POSTs = %d, want exactly 1", got)
	}
}
