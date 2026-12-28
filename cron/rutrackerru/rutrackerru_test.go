package rutrackerru

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"jacorange/app"
	"jacorange/core"
	"jacorange/internal/teststore"
)

const ruTrackerSearchPage = `<html><body><table>
<tr id="tor_7001">
  <td>1</td>
  <td><a href="./viewtopic.php?t=7001">Убить Кастро / Killing Castro (2026) WEB-DL 720p</a>
      <a class="gen" href="tracker.php?f=1748">Зарубежные фильмы 2025-2026</a>
      <a href="magnet:?xt=urn:btih:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb">magnet</a></td>
  <td>2</td><td>3</td><td>4</td><td><u>3.5 GB</u></td>
  <td class="seedmed"><b>8</b></td><td class="leechmed"><b>1</b></td><td>3</td>
  <td><u>1798450200</u></td>
</tr>
</table></body></html>`

func TestPublicQuickSearchNeedsNoLogin(t *testing.T) {
	core.SetSessionStoreDir(t.TempDir())
	var searches int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/tracker.php" {
			http.NotFound(w, r)
			return
		}
		searches++
		_, _ = w.Write([]byte(ruTrackerSearchPage))
	}))
	defer srv.Close()

	cfg := app.DefaultConfig()
	cfg.RuTrackerRU.Host = srv.URL
	db := teststore.New(cfg, t.TempDir())
	p := New(cfg, db, t.TempDir())
	added, err := p.QuickSearch(context.Background(), "Убить Кастро")
	if err != nil {
		t.Fatalf("QuickSearch: %v", err)
	}
	if added != 1 {
		t.Errorf("added = %d, want 1", added)
	}
	if searches != 1 {
		t.Errorf("searches = %d, want 1", searches)
	}
}
