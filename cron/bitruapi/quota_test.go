package bitruapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"jacorange/app"
	"jacorange/core"
	"jacorange/internal/teststore"
	"jacorange/storage"
)

func TestDownloadDailyLimitRecordsLearnedLimitAndBlocks(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<html><body><title>Ошибка - bitru.org</title>Достигнут суточный лимит скачиваний</body></html>`))
	}))
	defer srv.Close()

	ctx := context.Background()
	db := teststore.New(app.DefaultConfig(), t.TempDir())
	now := time.Now()
	day := storage.QuotaDay(now)
	if res, err := db.ReserveQuota(ctx, quotaTracker, storage.QuotaOwnerSweep, day, now); err != nil || !res.Allowed {
		t.Fatalf("seed reserve: %+v, %v", res, err)
	}
	p := newTestParser(srv.URL)
	p.DB = db
	p.DataDir = t.TempDir()

	if _, err := p.download(ctx, srv.URL+"/download.php?id=1", srv.URL+"/"); !errors.Is(err, core.ErrRateLimited) {
		t.Fatalf("download = %v, want a rate-limit wait", err)
	}
	st, err := db.LoadQuota(ctx, quotaTracker)
	if err != nil {
		t.Fatal(err)
	}
	if st.LearnedLimit != 1 {
		t.Errorf("learned limit = %d, want 1 completed download", st.LearnedLimit)
	}
	if !st.BlockedUntil.After(time.Now()) {
		t.Errorf("blocked until = %v, want a future reset", st.BlockedUntil)
	}
	if st.Used != 1 {
		t.Errorf("used = %d, want the refused download refunded (1)", st.Used)
	}
}
