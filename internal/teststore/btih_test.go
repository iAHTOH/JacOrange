package teststore

import (
	"context"
	"errors"
	"testing"
	"time"

	"jacorange/app"
	"jacorange/core"
	"jacorange/storage"
)

func magnetWithBTIH(btih string, suffix string) string {
	return "magnet:?xt=urn:btih:" + btih + suffix
}

func TestFindByBTIHReturnsAllPostings(t *testing.T) {
	cfg := app.DefaultConfig()
	s := New(cfg, t.TempDir())

	h1 := "0123456789abcdef0123456789abcdef01234567"
	h2 := "fedcba9876543210fedcba9876543210fedcba98"
	now := time.Now().UTC()

	// One release carried by two trackers in two different buckets, plus an
	// unrelated record in the same bucket.
	if err := s.SaveBucket("matrix:matrix", map[string]storage.TorrentDetails{
		"https://tracker.example/1": {
			"trackerName": "kinozal", "url": "https://tracker.example/1",
			"title": "Матрица (1999) HDRip", "name": "Матрица", "originalname": "The Matrix",
			"magnet": magnetWithBTIH(h1, "&dn=matrix"), "types": []string{"movie"},
			"createTime": now.Format(time.RFC3339), "updateTime": now.Format(time.RFC3339),
		},
		"https://tracker.example/2": {
			"trackerName": "kinozal", "url": "https://tracker.example/2",
			"title": "Матрица (1999) BDRip", "name": "Матрица", "originalname": "The Matrix",
			"magnet": magnetWithBTIH(h1, "&dn=matrix2"), "types": []string{"movie"},
			"createTime": now.Format(time.RFC3339), "updateTime": now.Format(time.RFC3339),
		},
	}, now); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveBucket("dune:dune", map[string]storage.TorrentDetails{
		"https://tracker.example/3": {
			"trackerName": "kinozal", "url": "https://tracker.example/3",
			"title": "Дюна (2021) 1080p", "name": "Дюна", "originalname": "Dune",
			"magnet": magnetWithBTIH(h2, "&dn=dune"), "types": []string{"movie"},
			"createTime": now.Format(time.RFC3339), "updateTime": now.Format(time.RFC3339),
		},
	}, now); err != nil {
		t.Fatal(err)
	}

	btih, ok := core.DecodeBTIH(h1)
	if !ok {
		t.Fatal("setup: bad btih")
	}
	got, err := s.FindByBTIH(context.Background(), btih)
	if err != nil {
		t.Fatalf("FindByBTIH: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("FindByBTIH returned %d records, want 2: %#v", len(got), got)
	}
	urls := map[string]bool{}
	for _, rec := range got {
		urls[asString(rec["url"])] = true
	}
	if !urls["https://tracker.example/1"] || !urls["https://tracker.example/2"] {
		t.Errorf("FindByBTIH urls = %v, want both trackers", urls)
	}
	if got := storage.BucketKeyOf(got[0]); got == "" {
		t.Error("returned record lost its bucket key")
	}

	// Cancelled context must fail instead of scanning.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.FindByBTIH(ctx, btih); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled FindByBTIH error = %v, want context.Canceled", err)
	}
}
