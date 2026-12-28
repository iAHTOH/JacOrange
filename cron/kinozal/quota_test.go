package kinozal

import (
	"context"
	"errors"
	"testing"
	"time"

	"jacorange/app"
	"jacorange/core"
	"jacorange/internal/teststore"
	"jacorange/storage"
)

func TestHandleViewLimitLearnsExactDailyLimit(t *testing.T) {
	ctx := context.Background()
	db := teststore.New(app.DefaultConfig(), t.TempDir())
	p := &Parser{DB: db, DataDir: t.TempDir()}

	err := p.handleViewLimit(ctx, "Увы, вы Зритель. Вам доступно к просмотру всего 200 раздач в сутки")
	if !errors.Is(err, core.ErrRateLimited) {
		t.Fatalf("handleViewLimit = %v, want a rate-limit wait", err)
	}
	st, err := db.LoadQuota(ctx, trackerName)
	if err != nil {
		t.Fatal(err)
	}
	if st.LearnedLimit != 200 {
		t.Errorf("learned limit = %d, want 200", st.LearnedLimit)
	}
	if !st.BlockedUntil.After(time.Now()) {
		t.Errorf("blocked until = %v, want a future window", st.BlockedUntil)
	}
}

func TestHandleViewLimitLearnsLimitEmpirically(t *testing.T) {
	ctx := context.Background()
	db := teststore.New(app.DefaultConfig(), t.TempDir())
	now := time.Now()
	day := storage.QuotaDay(now)
	for i := 0; i < 3; i++ {
		if res, err := db.ReserveQuota(ctx, trackerName, storage.QuotaOwnerSweep, day, now); err != nil || !res.Allowed {
			t.Fatalf("reserve %d: %+v, %v", i, res, err)
		}
	}
	p := &Parser{DB: db, DataDir: t.TempDir()}
	if err := p.handleViewLimit(ctx, "суточный лимит без числа"); !errors.Is(err, core.ErrRateLimited) {
		t.Fatalf("handleViewLimit = %v, want a rate-limit wait", err)
	}
	st, err := db.LoadQuota(ctx, trackerName)
	if err != nil {
		t.Fatal(err)
	}
	if st.LearnedLimit != 3 {
		t.Errorf("learned limit = %d, want 3 spent views", st.LearnedLimit)
	}
}

// A repeated LAMPA lookup of a row already stored with a magnet must not spend
// another view: the index already has everything the response needs.
func TestResolveLiveMagnetsReusesStoredMagnetWithoutQuota(t *testing.T) {
	ctx := context.Background()
	db := teststore.New(app.DefaultConfig(), t.TempDir())
	const (
		name   = "Матрица"
		orig   = "The Matrix"
		urlv   = "https://kinozal.me/details.php?id=42"
		magnet = "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567"
	)
	key := db.KeyDb(name, orig)
	if err := db.SaveBucket(key, map[string]storage.TorrentDetails{
		urlv: {
			"trackerName":  "kinozal",
			"url":          urlv,
			"name":         name,
			"originalname": orig,
			"title":        "Матрица (1999)",
			"magnet":       magnet,
		},
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	day := storage.QuotaDay(now)
	if err := db.RecordQuotaLimit(ctx, trackerName, 1, true); err != nil {
		t.Fatal(err)
	}
	if res, err := db.ReserveQuota(ctx, trackerName, storage.QuotaOwnerLive, day, now); err != nil || !res.Allowed {
		t.Fatalf("seed quota: %+v, %v", res, err)
	}

	p := &Parser{DB: db}
	items := []storage.TorrentDetails{{
		"name":         name,
		"originalname": orig,
		"url":          urlv,
		"title":        "Матрица (1999)",
	}}
	p.resolveLiveMagnets(ctx, items)
	if got, _ := items[0]["magnet"].(string); got != magnet {
		t.Fatalf("magnet = %q, want stored magnet %q", got, magnet)
	}
	st, err := db.LoadQuota(ctx, trackerName)
	if err != nil {
		t.Fatal(err)
	}
	if st.Used != 1 {
		t.Errorf("quota used = %d, want 1 (no extra spend)", st.Used)
	}
}
