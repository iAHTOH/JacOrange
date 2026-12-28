package bitru

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"jacorange/app"
	"jacorange/core"
	"jacorange/internal/teststore"
	"jacorange/storage"
)

func TestDailyLimitPageLearnsLimitAndBlocksUntilReset(t *testing.T) {
	oldGap := bitruRequestGap
	bitruRequestGap = 0
	t.Cleanup(func() { bitruRequestGap = oldGap })

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`<html><body><title>Ошибка - bitru.org</title>Достигнут суточный лимит скачиваний</body></html>`))
	}))
	defer srv.Close()

	ctx := context.Background()
	cfg := app.DefaultConfig()
	cfg.Bitru.Host = srv.URL
	cfg.Bitru.FetchMode = "standard"
	db := teststore.New(cfg, t.TempDir())
	now := time.Now()
	day := storage.QuotaDay(now)
	// Two downloads already succeeded today before the limit answered.
	for i := 0; i < 2; i++ {
		if res, err := db.ReserveQuota(ctx, trackerName, storage.QuotaOwnerSweep, day, now); err != nil || !res.Allowed {
			t.Fatalf("seed reserve %d: %+v, %v", i, res, err)
		}
	}
	p := &Parser{Config: cfg, DB: db, DataDir: t.TempDir(), Fetcher: core.NewFetcher(cfg)}

	if _, err := p.download(ctx, srv.URL+"/download.php?id=1", srv.URL+"/details.php?id=1"); !errors.Is(err, core.ErrRateLimited) {
		t.Fatalf("download = %v, want a rate-limit wait", err)
	}
	st, err := db.LoadQuota(ctx, trackerName)
	if err != nil {
		t.Fatal(err)
	}
	if st.LearnedLimit != 2 {
		t.Errorf("learned limit = %d, want 2 completed downloads", st.LearnedLimit)
	}
	if !st.BlockedUntil.After(time.Now()) {
		t.Errorf("blocked until = %v, want a future reset", st.BlockedUntil)
	}
	if st.Used != 2 {
		t.Errorf("used = %d, want the refused download refunded (2)", st.Used)
	}

	// The next call is refused without touching the tracker again.
	if _, err := p.download(ctx, srv.URL+"/download.php?id=2", srv.URL+"/details.php?id=2"); !errors.Is(err, core.ErrRateLimited) {
		t.Fatalf("blocked download = %v, want a rate-limit wait", err)
	}
	if calls.Load() != 1 {
		t.Errorf("tracker calls = %d, want 1", calls.Load())
	}
}

func TestQuickSearchSecondCallUsesStoredMagnetWithoutQuota(t *testing.T) {
	oldGap := bitruRequestGap
	bitruRequestGap = 0
	t.Cleanup(func() { bitruRequestGap = oldGap })

	var downloads atomic.Int32
	const page = `<html><body><div id="logo"></div>
<div class="b-title">
  <a href="details.php?id=123">x</a>
  <div class="it-title">Фильм / Film (2024)</div>
  <span class="b-seeders">5</span><span class="b-leechers">1</span>
  <td title="Размер">1.5 GB</td>
  <div class="ellips"><span>28 Декабря 2026 в 12:00 от <a href="#">uploader</a></span></div>
</div></body></html>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/browse.php":
			if !strings.Contains(r.URL.Query().Get("s"), "Фильм") {
				_, _ = w.Write([]byte(`<html><body><div id="logo"></div></body></html>`))
				return
			}
			_, _ = w.Write([]byte(page))
		case "/download.php":
			downloads.Add(1)
			_, _ = w.Write([]byte(bitruTorrentFixture))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	ctx := context.Background()
	cfg := app.DefaultConfig()
	cfg.Bitru.Host = srv.URL
	cfg.Bitru.FetchMode = "standard"
	db := teststore.New(cfg, t.TempDir())
	p := &Parser{Config: cfg, DB: db, DataDir: t.TempDir(), Fetcher: core.NewFetcher(cfg)}

	added, err := p.QuickSearch(ctx, "Фильм")
	if err != nil {
		t.Fatalf("first QuickSearch: %v", err)
	}
	if added != 1 || downloads.Load() != 1 {
		t.Fatalf("first QuickSearch added=%d downloads=%d, want 1/1", added, downloads.Load())
	}
	if _, err := p.QuickSearch(ctx, "Фильм"); err != nil {
		t.Fatalf("second QuickSearch: %v", err)
	}
	if downloads.Load() != 1 {
		t.Errorf("second lookup downloaded again: downloads=%d, want 1", downloads.Load())
	}
	st, err := db.LoadQuota(ctx, trackerName)
	if err != nil {
		t.Fatal(err)
	}
	if st.Used != 1 {
		t.Errorf("quota used = %d, want 1", st.Used)
	}
}
