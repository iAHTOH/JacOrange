package uztracker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"jacorange/app"
	"jacorange/core"
	"jacorange/internal/teststore"
)

const uzSearchPage = `<html><body><table>
<tr id="tor_501">
  <td>1</td>
  <td><a href="./viewtopic.php?t=501" class="tLink">Убить Кастро / Killing Castro (2026) WEB-DL 1080p</a>
      <a class="gen" href="/tracker?f=3">Кинофильмы</a>
      <a href="magnet:?xt=urn:btih:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa">magnet</a></td>
  <td>2</td><td>3</td><td>4</td><td><u>7.4 GB</u></td>
  <td class="seedmed"><b>15</b></td><td class="leechmed"><b>2</b></td><td>5</td>
  <td><u>1798450000</u></td>
</tr>
</table></body></html>`

func TestQuickSearchLogsInWithCSRFTokenAndStoresRows(t *testing.T) {
	core.SetSessionStoreDir(t.TempDir())
	var loginPosts, tokenOK, searchAuth atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login":
			if r.Method == http.MethodGet {
				http.SetCookie(w, &http.Cookie{Name: "csrf", Value: "abc", Path: "/"})
				_, _ = w.Write([]byte(`<form action="/login" method="post"><input type="hidden" name="_token" value="tok-123"></form>`))
				return
			}
			loginPosts.Add(1)
			_ = r.ParseForm()
			if r.Form.Get("_token") == "tok-123" && r.Form.Get("login_username") == "user" &&
				r.Form.Get("login_password") == "pass" && strings.Contains(r.Header.Get("Cookie"), "csrf=abc") {
				tokenOK.Add(1)
			}
			http.SetCookie(w, &http.Cookie{Name: "bb_session", Value: "ok", Path: "/"})
			w.Header().Set("Location", "/")
			w.WriteHeader(http.StatusFound)
		case "/tracker":
			if strings.Contains(r.Header.Get("Cookie"), "bb_session=ok") {
				searchAuth.Add(1)
			}
			_, _ = w.Write([]byte(uzSearchPage))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfg := app.DefaultConfig()
	cfg.UzTracker.Host = srv.URL
	cfg.UzTracker.Login = app.LoginSettings{U: "user", P: "pass"}
	db := teststore.New(cfg, t.TempDir())
	p := New(cfg, db, t.TempDir())

	added, err := p.QuickSearch(context.Background(), "Убить Кастро")
	if err != nil {
		t.Fatalf("QuickSearch: %v", err)
	}
	if added != 1 {
		t.Errorf("added = %d, want 1", added)
	}
	if loginPosts.Load() != 1 || tokenOK.Load() != 1 {
		t.Errorf("loginPosts=%d tokenOK=%d, want 1/1", loginPosts.Load(), tokenOK.Load())
	}
	if searchAuth.Load() == 0 {
		t.Error("search request was not sent with the freshly obtained session")
	}
}
