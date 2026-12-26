package pgdb

import (
	"context"
	"testing"
	"time"

	"jacorange/core"
	"jacorange/storage"
)

func TestFindByBTIHUsesIndexedColumn(t *testing.T) {
	db := newTestDB(t)
	key, bucket := sampleTorrents()
	if err := db.SaveBucket(key, bucket, time.Now().UTC()); err != nil {
		t.Fatalf("SaveBucket: %v", err)
	}
	h, ok := core.MagnetBTIH(bucket["https://tracker.example/1"]["magnet"].(string))
	if !ok {
		t.Fatal("setup: sample magnet has no btih")
	}
	got, err := db.FindByBTIH(context.Background(), h)
	if err != nil {
		t.Fatalf("FindByBTIH: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("FindByBTIH returned %d records, want 1", len(got))
	}
	if got[0]["url"] != "https://tracker.example/1" {
		t.Errorf("url = %v", got[0]["url"])
	}
	if keyOf := storage.BucketKeyOf(got[0]); keyOf != key {
		t.Errorf("BucketKeyOf = %q, want %q", keyOf, key)
	}

	missing := [20]byte{1, 2, 3}
	got, err = db.FindByBTIH(context.Background(), missing)
	if err != nil {
		t.Fatalf("FindByBTIH missing: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("missing btih returned %d records", len(got))
	}
}
