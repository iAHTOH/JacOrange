package pgdb

import (
	"context"
	"testing"
	"time"

	"jacorange/storage"
)

// The card must report what the database actually holds: exact row counts, the
// database size from the catalogues, per-table breakdown and per-tracker
// counts — and the weights must be plausible, not copies of each other.
func TestStorageStats(t *testing.T) {
	db := newTestDB(t)
	key, bucket := sampleTorrents()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	bucket["https://tracker.example/2"] = map[string]any{
		"trackerName":  "kinozal",
		"url":          "https://tracker.example/2",
		"title":        "Матрица (1999) HDRip",
		"name":         "Матрица",
		"originalname": "The Matrix",
		"relased":      1999,
		"createTime":   now,
		"updateTime":   now,
		"magnet":       "magnet:?xt=urn:btih:FEDCBA9876543210FEDCBA9876543210FEDCBA98",
	}
	if err := db.SaveBucket(key, bucket, time.Now().UTC()); err != nil {
		t.Fatalf("SaveBucket: %v", err)
	}

	got, err := db.StorageStats(context.Background())
	if err != nil {
		t.Fatalf("StorageStats: %v", err)
	}
	if got.Backend != "postgresql" || got.Version == "" || got.Database == "" {
		t.Fatalf("backend = %q, version = %q, database = %q", got.Backend, got.Version, got.Database)
	}
	// Two buckets worth of sources with different info-hashes: two releases.
	if got.Torrents != 2 {
		t.Errorf("torrents = %d, want 2", got.Torrents)
	}
	if got.Sources != 2 {
		t.Errorf("sources = %d, want 2", got.Sources)
	}
	if got.Bytes <= 0 || got.TableBytes <= 0 || got.IndexBytes <= 0 {
		t.Errorf("sizes: bytes=%d table=%d index=%d, want all > 0", got.Bytes, got.TableBytes, got.IndexBytes)
	}
	// The database cannot be smaller than the tables inside it.
	if got.Bytes < got.Tables[0].Bytes {
		t.Errorf("database (%d) is smaller than its largest table (%d)", got.Bytes, got.Tables[0].Bytes)
	}
	// The trigram indexes are the bigger half of a search table; if the split
	// silently came back as "everything is data" the operator would be looking
	// at the wrong number when planning disk.
	var hasTorrents bool
	for _, tbl := range got.Tables {
		if tbl.Name == "torrents" {
			hasTorrents = true
			if tbl.Rows != 2 {
				t.Errorf("torrents table rows = %d, want 2", tbl.Rows)
			}
			// Total covers the heap, the TOAST table and the indexes, so it
			// can exceed the sum but never fall below it.
			if tbl.Bytes < tbl.TableBytes+tbl.IndexBytes {
				t.Errorf("total %d < table %d + index %d", tbl.Bytes, tbl.TableBytes, tbl.IndexBytes)
			}
		}
	}
	if !hasTorrents {
		t.Errorf("torrents table is missing from the breakdown: %+v", got.Tables)
	}
	if len(got.Trackers) == 0 {
		t.Fatalf("no per-tracker counts: %+v", got.Trackers)
	}
	if got.Newest == "" || got.Oldest == "" {
		t.Errorf("freshness: newest=%q oldest=%q", got.Newest, got.Oldest)
	}
}

// StatsByTracker reports per-tracker totals and the bucket keys that carry
// rows of that tracker — the SQL replacement for lostfilm's old FastDB +
// OpenRead walk. Tracker names compare case-insensitively and whitespace-only
// magnets count as missing.
func TestStatsByTracker(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)

	key1 := "альфа:alpha"
	bucket1 := map[string]storage.TorrentDetails{
		"https://lostfilm.example/1": {
			"trackerName": "lostfilm", "url": "https://lostfilm.example/1",
			"title": "Альфа 1 серия", "name": "Альфа", "originalname": "Alpha",
			"magnet":     "magnet:?xt=urn:btih:1111111111111111111111111111111111111111",
			"createTime": now, "updateTime": now, "types": []string{"serial"},
		},
		"https://lostfilm.example/2": {
			"trackerName": "LostFilm", "url": "https://lostfilm.example/2",
			"title": "Альфа 2 серия", "name": "Альфа", "originalname": "Alpha",
			"magnet":     "   ",
			"createTime": now, "updateTime": now, "types": []string{"serial"},
		},
		"https://kinozal.example/3": {
			"trackerName": "kinozal", "url": "https://kinozal.example/3",
			"title": "Альфа 3 серия", "name": "Альфа", "originalname": "Alpha",
			"magnet":     "magnet:?xt=urn:btih:3333333333333333333333333333333333333333",
			"createTime": now, "updateTime": now, "types": []string{"serial"},
		},
	}
	key2 := "бета:beta"
	bucket2 := map[string]storage.TorrentDetails{
		"https://lostfilm.example/4": {
			"trackerName": "lostfilm", "url": "https://lostfilm.example/4",
			"title": "Бета 1 серия", "name": "Бета", "originalname": "Beta",
			"magnet":     "magnet:?xt=urn:btih:4444444444444444444444444444444444444444",
			"createTime": now, "updateTime": now, "types": []string{"serial"},
		},
		"https://lostfilm.example/5": {
			"trackerName": "lostfilm", "url": "https://lostfilm.example/5",
			"title": "Бета 2 серия", "name": "Бета", "originalname": "Beta",
			"createTime": now, "updateTime": now, "types": []string{"serial"},
		},
	}
	if err := db.SaveBucket(key1, bucket1, time.Now().UTC()); err != nil {
		t.Fatalf("SaveBucket key1: %v", err)
	}
	if err := db.SaveBucket(key2, bucket2, time.Now().UTC()); err != nil {
		t.Fatalf("SaveBucket key2: %v", err)
	}

	got, err := db.StatsByTracker(ctx, "lostfilm")
	if err != nil {
		t.Fatalf("StatsByTracker: %v", err)
	}
	if got.Tracker != "lostfilm" {
		t.Errorf("Tracker = %q, want lostfilm", got.Tracker)
	}
	if got.Total != 4 || got.WithMagnet != 2 || got.WithoutMagnet != 2 {
		t.Errorf("counts total/with/without = %d/%d/%d, want 4/2/2", got.Total, got.WithMagnet, got.WithoutMagnet)
	}
	if got.KeysCount != 2 || len(got.Keys) != 2 {
		t.Errorf("keys = %v (count %d), want both buckets", got.Keys, got.KeysCount)
	}
	if len(got.Keys) == 2 && (got.Keys[0] != key1 || got.Keys[1] != key2) {
		t.Errorf("Keys = %v, want sorted [%s %s]", got.Keys, key1, key2)
	}

	empty, err := db.StatsByTracker(ctx, "no-such-tracker")
	if err != nil {
		t.Fatalf("StatsByTracker(unknown): %v", err)
	}
	if empty.Total != 0 || empty.WithMagnet != 0 || empty.WithoutMagnet != 0 || empty.KeysCount != 0 || len(empty.Keys) != 0 {
		t.Errorf("unknown tracker = %+v, want zeros", empty)
	}

	blank, err := db.StatsByTracker(ctx, "   ")
	if err != nil {
		t.Fatalf("StatsByTracker(blank): %v", err)
	}
	if blank.Total != 0 || blank.KeysCount != 0 {
		t.Errorf("blank tracker = %+v, want zeros", blank)
	}
}
