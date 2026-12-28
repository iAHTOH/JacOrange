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
	"jacorange/internal/teststore"
	"jacorange/search"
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

// The search page is ordered by upload date: a query for "Джентльмены" lists
// the 2026 series above the 2019 film. The card hint must pick the film rows
// instead of storing only the newest same-named series.
func TestQuickSearchHintedPicksTheCardYearAndType(t *testing.T) {
	core.SetSessionStoreDir(t.TempDir())
	searchRow := func(id, forum, title string, seeds int) string {
		return `<tr id="trs-tr-` + id + `" class="tCenter hl-tr">` +
			`<td><a class="gen f" href="tracker.php?f=` + forum + `">Форум</a></td>` +
			`<td><a class="med tLink" href="viewtopic.php?t=` + id + `">` + title + `</a></td>` +
			`<td><a class="small tr-dl dl-stub" href="dl.php?t=` + id + `">3.21&nbsp;GB &#8595;</a></td>` +
			`<td><b class="seedmed">` + fmt.Sprint(seeds) + `</b></td>` +
			`<td class="row4 leechmed bold" title="Личи">1</td>` +
			`<td data-ts_text="1759502016"><p>3-Окт-25</p></td></tr>`
	}
	page := `<html><head><title>rutracker — Поиск</title></head><body>` +
		searchRow("202", "842", "Джентльмены / The Gentlemen / Сезон: 2 / Серии: 1-8 из 8 (Гай Ричи) [2026, Великобритания, WEB-DL 1080p]", 900) +
		searchRow("201", "1950", "Джентльмены / The Gentlemen (Гай Ричи / Guy Ritchie) [2019, США, боевик, комедия, криминал, BDRip]", 300) +
		`</body></html>`
	topic := `<html><head><title>Тема</title></head><body>` +
		`<a href="magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567&amp;tr=http%3A%2F%2Fbt.example%2Fannounce" class="med magnet-link">magnet</a>` +
		`</body></html>`

	toCP1251 := func(s string) []byte {
		out := make([]byte, 0, len(s))
		for _, r := range s {
			switch {
			case r < 0x80:
				out = append(out, byte(r))
			case r >= 0x410 && r <= 0x44F:
				out = append(out, byte(r-0x410+0xC0))
			case r == 'Ё':
				out = append(out, 0xA8)
			case r == 'ё':
				out = append(out, 0xB8)
			default:
				out = append(out, '?')
			}
		}
		return out
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/forum/tracker.php":
			_, _ = w.Write(toCP1251(page))
		case "/forum/viewtopic.php":
			_, _ = w.Write(toCP1251(topic))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfg := app.DefaultConfig()
	cfg.Rutracker.Host = srv.URL
	cfg.Rutracker.FetchMode = "standard"
	cfg.FlareSolverr.Enable = false
	db := teststore.New(cfg, t.TempDir())
	p := New(cfg, db, t.TempDir())
	p.cookieMu.Lock()
	p.cookie = "bb_session=ok"
	p.cookieT = time.Now()
	p.cookieMu.Unlock()

	added, err := p.QuickSearchHinted(context.Background(), "Джентльмены", search.LiveSearchHint{Year: 2019, IsSerial: 1})
	if err != nil {
		t.Fatalf("QuickSearchHinted: %v", err)
	}
	if added != 1 {
		t.Fatalf("added = %d, want the single 2019 film row", added)
	}
	bucket, err := db.OpenReadOrEmpty(db.KeyDb("Джентльмены", "The Gentlemen"))
	if err != nil {
		t.Fatal(err)
	}
	if len(bucket) != 1 {
		t.Fatalf("bucket has %d rows, want 1: %+v", len(bucket), bucket)
	}
	for _, row := range bucket {
		if !strings.Contains(asString(row["url"]), "t=201") {
			t.Errorf("saved url = %v, want the 2019 film row t=201", row["url"])
		}
		if strings.Contains(asString(row["title"]), "Сезон") {
			t.Errorf("a series row survived the film hint: %v", row["title"])
		}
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
