package torrentpier

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"jacorange/app"
	"jacorange/core"
	"jacorange/internal/teststore"
)

func TestQuickSearchRateLimitStopsDownloadsAndKeepsReadyRows(t *testing.T) {
	for _, status := range []int{http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			core.SetSessionStoreDir(t.TempDir())
			var pageCalls, downloads atomic.Int32
			row := strings.Split(uzNewMarkupFixture, `<tr class="tCenter hl-tr" id="tor_75728">`)[0]
			broken := strings.ReplaceAll(row,
				"cccccccccccccccccccccccccccccccccccccccc",
				"1148efbfbd68efbfbd5fefbfbdefbfbdefbfbdd5")
			page := broken + strings.ReplaceAll(broken, "75727", "75729") +
				strings.ReplaceAll(row, "75727", "75730")
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/dl/") {
					downloads.Add(1)
					w.WriteHeader(status)
					return
				}
				pageCalls.Add(1)
				_, _ = w.Write([]byte(page))
			}))
			defer srv.Close()
			cfg := app.DefaultConfig()
			cfg.UzTracker.Host = srv.URL
			cfg.FlareSolverr.Enable = false
			db := teststore.New(cfg, t.TempDir())
			p := New(Options{
				Name: "uztracker", SearchPath: "tracker", Types: testTypes,
				Settings: func(c *app.Config) *app.TrackerSettings { return &c.UzTracker },
			}, cfg, db, t.TempDir())
			added, err := p.QuickSearch(context.Background(), "Фильм")
			if added != 1 || !errors.Is(err, core.ErrRateLimited) {
				t.Fatalf("поиск = (%d, %v), нужна сохранённая строка и ожидание лимита", added, err)
			}
			bucket, err := db.OpenReadOrEmpty(db.KeyDb("Фильм", "Film"))
			if err != nil {
				t.Fatal(err)
			}
			if len(bucket) != 1 {
				t.Fatalf("готовая строка потеряна после отказа скачивания: %d", len(bucket))
			}
			if _, err := p.QuickSearch(context.Background(), "Другой фильм"); !errors.Is(err, core.ErrRateLimited) {
				t.Fatalf("повторный поиск проигнорировал окно ожидания: %v", err)
			}
			if downloads.Load() != 1 || pageCalls.Load() != 1 {
				t.Fatalf("после отказа продолжились запросы: страниц=%d, скачиваний=%d", pageCalls.Load(), downloads.Load())
			}
		})
	}
}
