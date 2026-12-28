package teststore

import (
	"context"
	"testing"
	"time"

	"jacorange/app"
	"jacorange/storage"
)

func TestQuotaSplitsDailyLimitBetweenSweepAndLive(t *testing.T) {
	db := New(app.DefaultConfig(), t.TempDir())
	ctx := context.Background()
	if err := db.RecordQuotaLimit(ctx, "kinozal", 100, true); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.Local)
	day := storage.QuotaDay(now)
	for i := 0; i < 80; i++ {
		res, err := db.ReserveQuota(ctx, "kinozal", storage.QuotaOwnerSweep, day, now)
		if err != nil {
			t.Fatal(err)
		}
		if !res.Allowed {
			t.Fatalf("sweep reservation %d denied: %s", i+1, res.Reason)
		}
	}
	res, err := db.ReserveQuota(ctx, "kinozal", storage.QuotaOwnerSweep, day, now)
	if err != nil {
		t.Fatal(err)
	}
	if res.Allowed {
		t.Fatal("sweep spent more than 80% of the daily limit")
	}
	// The remaining 20% stays available to LAMPA/live search.
	for i := 0; i < 20; i++ {
		res, err := db.ReserveQuota(ctx, "kinozal", storage.QuotaOwnerLive, day, now)
		if err != nil {
			t.Fatal(err)
		}
		if !res.Allowed {
			t.Fatalf("live reservation %d denied: %s", i+1, res.Reason)
		}
	}
	res, err = db.ReserveQuota(ctx, "kinozal", storage.QuotaOwnerLive, day, now)
	if err != nil {
		t.Fatal(err)
	}
	if res.Allowed {
		t.Fatal("live search spent more than the learned daily limit")
	}
}

func TestQuotaSweepStopsAtEightyPercentOfTotalUsed(t *testing.T) {
	db := New(app.DefaultConfig(), t.TempDir())
	ctx := context.Background()
	if err := db.RecordQuotaLimit(ctx, "bitru", 100, true); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.Local)
	day := storage.QuotaDay(now)
	// Live search spends 50 first. The background sweep can still take the
	// total up to 80, not 80 more of its own.
	for i := 0; i < 50; i++ {
		res, err := db.ReserveQuota(ctx, "bitru", storage.QuotaOwnerLive, day, now)
		if err != nil || !res.Allowed {
			t.Fatalf("live reservation %d: allowed=%v err=%v reason=%s", i+1, res.Allowed, err, res.Reason)
		}
	}
	for i := 0; i < 30; i++ {
		res, err := db.ReserveQuota(ctx, "bitru", storage.QuotaOwnerSweep, day, now)
		if err != nil || !res.Allowed {
			t.Fatalf("sweep reservation %d: allowed=%v err=%v reason=%s", i+1, res.Allowed, err, res.Reason)
		}
	}
	res, err := db.ReserveQuota(ctx, "bitru", storage.QuotaOwnerSweep, day, now)
	if err != nil {
		t.Fatal(err)
	}
	if res.Allowed {
		t.Fatal("sweep pushed total usage past 80% of the daily limit")
	}
	// The reserved remainder is still available to live search.
	for i := 0; i < 20; i++ {
		res, err := db.ReserveQuota(ctx, "bitru", storage.QuotaOwnerLive, day, now)
		if err != nil || !res.Allowed {
			t.Fatalf("reserve live %d: allowed=%v err=%v reason=%s", i+1, res.Allowed, err, res.Reason)
		}
	}
}

func TestQuotaPersistsLimitAndResetsNextDay(t *testing.T) {
	db := New(app.DefaultConfig(), t.TempDir())
	ctx := context.Background()
	now := time.Date(2026, 12, 28, 23, 0, 0, 0, time.Local)
	day := storage.QuotaDay(now)
	if _, err := db.ReserveQuota(ctx, "bitru", storage.QuotaOwnerSweep, day, now); err != nil {
		t.Fatal(err)
	}
	// First sighting of the site limit is learned from the spent count.
	if err := db.RecordQuotaLimit(ctx, "bitru", 25, false); err != nil {
		t.Fatal(err)
	}
	// A later inferred limit must not overwrite the recorded one.
	if err := db.RecordQuotaLimit(ctx, "bitru", 10, false); err != nil {
		t.Fatal(err)
	}
	st, err := db.LoadQuota(ctx, "bitru")
	if err != nil {
		t.Fatal(err)
	}
	if st.LearnedLimit != 25 {
		t.Fatalf("learned limit = %d, want 25", st.LearnedLimit)
	}
	next := now.Add(2 * time.Hour) // local next day? only if crosses midnight
	// Use explicit next calendar day to avoid timezone surprises.
	next = time.Date(2026, 12, 29, 1, 0, 0, 0, time.Local)
	nextDay := storage.QuotaDay(next)
	for i := 0; i < 20; i++ { // 80% of 25 = 20
		res, err := db.ReserveQuota(ctx, "bitru", storage.QuotaOwnerSweep, nextDay, next)
		if err != nil || !res.Allowed {
			t.Fatalf("next day sweep reservation %d: allowed=%v err=%v reason=%s", i, res.Allowed, err, res.Reason)
		}
	}
	res, err := db.ReserveQuota(ctx, "bitru", storage.QuotaOwnerSweep, nextDay, next)
	if err != nil || res.Allowed {
		t.Fatalf("next day sweep exceeded 80%%: allowed=%v err=%v", res.Allowed, err)
	}
}

func TestQuotaBlockAndRefund(t *testing.T) {
	db := New(app.DefaultConfig(), t.TempDir())
	ctx := context.Background()
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.Local)
	day := storage.QuotaDay(now)
	res, err := db.ReserveQuota(ctx, "kinozal", storage.QuotaOwnerSweep, day, now)
	if err != nil || !res.Allowed {
		t.Fatalf("reserve: %+v %v", res, err)
	}
	if err := db.RefundQuota(ctx, "kinozal", storage.QuotaOwnerSweep, day); err != nil {
		t.Fatal(err)
	}
	st, _ := db.LoadQuota(ctx, "kinozal")
	if st.Used != 0 || st.SweepUsed != 0 {
		t.Fatalf("after refund: %+v", st)
	}
	if err := db.BlockQuota(ctx, "kinozal", now.Add(time.Hour), "daily limit"); err != nil {
		t.Fatal(err)
	}
	res, err = db.ReserveQuota(ctx, "kinozal", storage.QuotaOwnerLive, day, now)
	if err != nil || res.Allowed || res.Reason != "daily limit" {
		t.Fatalf("blocked reserve = %+v, %v", res, err)
	}
}
