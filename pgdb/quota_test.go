package pgdb

import (
	"context"
	"testing"
	"time"

	"jacorange/storage"
)

func TestPGDBQuotaLifecycle(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	const tracker = "quota-test"
	if _, err := db.pool.Exec(ctx, `DELETE FROM tracker_quotas WHERE tracker = $1`, tracker); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = db.pool.Exec(context.Background(), `DELETE FROM tracker_quotas WHERE tracker = $1`, tracker)
	})

	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.Local)
	day := storage.QuotaDay(now)
	if err := db.RecordQuotaLimit(ctx, tracker, 100, true); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 80; i++ {
		res, err := db.ReserveQuota(ctx, tracker, storage.QuotaOwnerSweep, day, now)
		if err != nil {
			t.Fatal(err)
		}
		if !res.Allowed {
			t.Fatalf("sweep reserve %d denied: %s", i+1, res.Reason)
		}
	}
	res, err := db.ReserveQuota(ctx, tracker, storage.QuotaOwnerSweep, day, now)
	if err != nil {
		t.Fatal(err)
	}
	if res.Allowed {
		t.Fatal("sweep passed 80% of the limit")
	}
	for i := 0; i < 20; i++ {
		res, err := db.ReserveQuota(ctx, tracker, storage.QuotaOwnerLive, day, now)
		if err != nil {
			t.Fatal(err)
		}
		if !res.Allowed {
			t.Fatalf("live reserve %d denied: %s", i+1, res.Reason)
		}
	}
	res, err = db.ReserveQuota(ctx, tracker, storage.QuotaOwnerLive, day, now)
	if err != nil {
		t.Fatal(err)
	}
	if res.Allowed {
		t.Fatal("live reserve passed the learned limit")
	}
	if err := db.RefundQuota(ctx, tracker, storage.QuotaOwnerLive, day); err != nil {
		t.Fatal(err)
	}
	st, err := db.LoadQuota(ctx, tracker)
	if err != nil {
		t.Fatal(err)
	}
	if st.Used != 99 || st.SweepUsed != 80 || st.LearnedLimit != 100 {
		t.Fatalf("state after refund = %+v", st)
	}
	until := now.Add(time.Hour)
	if err := db.BlockQuota(ctx, tracker, until, "test block"); err != nil {
		t.Fatal(err)
	}
	st, err = db.LoadQuota(ctx, tracker)
	if err != nil {
		t.Fatal(err)
	}
	if !st.BlockedUntil.Equal(until.UTC()) || st.BlockedReason != "test block" {
		t.Fatalf("block state = %+v", st)
	}
	// A new day resets the counters and clears the block.
	next := time.Date(2026, 12, 29, 1, 0, 0, 0, time.Local)
	nextDay := storage.QuotaDay(next)
	res, err = db.ReserveQuota(ctx, tracker, storage.QuotaOwnerSweep, nextDay, next)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Allowed || res.State.Day != nextDay || res.State.Used != 1 {
		t.Fatalf("next day reserve = %+v, %v", res, err)
	}
}
