package filedb

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"jacorange/app"
)

// The file backend counts what it has: one entry per index key, and the weight
// of the bucket files plus the masterDb.bz index they were rebuilt from.
func TestFileStorageStats(t *testing.T) {
	dir := t.TempDir()
	db := New(app.DefaultConfig(), dir)

	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, key := range []string{"матрица:matrix", "дюна:dune"} {
		bucket := map[string]TorrentDetails{
			"https://tracker.example/" + key: {
				"trackerName": "rutracker",
				"url":         "https://tracker.example/" + key,
				"title":       "Матрица (1999) BDRip",
				"name":        "Матрица",
				"relased":     1999,
				"createTime":  now,
				"updateTime":  now,
			},
		}
		if err := db.SaveBucketUnlocked(key, bucket, time.Now().UTC()); err != nil {
			t.Fatalf("SaveBucket(%s): %v", key, err)
		}
	}
	if err := db.SaveChangesToFile(); err != nil {
		t.Fatalf("SaveChangesToFile: %v", err)
	}

	got, err := db.StorageStats(context.Background())
	if err != nil {
		t.Fatalf("StorageStats: %v", err)
	}
	if got.Backend != "files" {
		t.Errorf("backend = %q, want files", got.Backend)
	}
	if got.Torrents != 2 || got.Buckets != 2 {
		t.Errorf("torrents/buckets = %d/%d, want 2/2", got.Torrents, got.Buckets)
	}
	if got.Bytes <= 0 {
		t.Errorf("bytes = %d, want the bucket files to weigh something", got.Bytes)
	}
	if got.CollectedAt == "" {
		t.Error("collectedAt is empty")
	}

	// The weight must be the real size on disk, not a guess: sum the files.
	var want int64
	_ = filepath.Walk(filepath.Join(dir, "fdb"), func(path string, info os.FileInfo, err error) error {
		if err == nil && info != nil && !info.IsDir() {
			want += info.Size()
		}
		return nil
	})
	if info, err := os.Stat(filepath.Join(dir, "masterDb.bz")); err == nil {
		want += info.Size()
	}
	if got.Bytes != want {
		t.Errorf("bytes = %d, on-disk sum = %d", got.Bytes, want)
	}
}

// A box whose Data/fdb has not been created yet (a fresh install, a test) must
// answer with zeros rather than an error.
func TestFileStorageStatsEmpty(t *testing.T) {
	db := New(app.DefaultConfig(), t.TempDir())
	got, err := db.StorageStats(context.Background())
	if err != nil {
		t.Fatalf("StorageStats: %v", err)
	}
	if got.Backend != "files" || got.Torrents != 0 || got.Bytes != 0 {
		t.Fatalf("got %+v, want an empty file store", got)
	}
}

// A cancelled context must interrupt the walk instead of reading 131k files to
// the end: the endpoint that triggers it is a browser request.
func TestFileStorageStatsHonoursContext(t *testing.T) {
	dir := t.TempDir()
	db := New(app.DefaultConfig(), dir)
	fdb := filepath.Join(dir, "fdb", "ab")
	if err := os.MkdirAll(fdb, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	for i := 0; i < 200; i++ {
		name := filepath.Join(fdb, "bucket"+string(rune('a'+i%26))+".gz")
		if err := os.WriteFile(name, []byte("x"), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := db.StorageStats(ctx); err == nil {
		t.Fatal("StorageStats finished a full walk with a cancelled context")
	}
}

// StatsByTracker counts the tracker's rows across buckets and returns the
// carrying keys sorted — the same shape the PostgreSQL SQL aggregation gives.
func TestFileStatsByTracker(t *testing.T) {
	dir := t.TempDir()
	db := New(app.DefaultConfig(), dir)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for key, bucket := range map[string]map[string]TorrentDetails{
		"альфа:alpha": {
			"https://lostfilm.example/1": {"trackerName": "lostfilm", "url": "https://lostfilm.example/1", "title": "Альфа", "name": "Альфа", "magnet": "magnet:?xt=urn:btih:1", "createTime": now, "updateTime": now, "types": []string{"serial"}},
			"https://lostfilm.example/2": {"trackerName": "LostFilm", "url": "https://lostfilm.example/2", "title": "Альфа 2", "name": "Альфа", "magnet": "  ", "createTime": now, "updateTime": now, "types": []string{"serial"}},
			"https://rutor.example/3":    {"trackerName": "rutor", "url": "https://rutor.example/3", "title": "Альфа 3", "name": "Альфа", "magnet": "magnet:?xt=urn:btih:3", "createTime": now, "updateTime": now, "types": []string{"serial"}},
		},
		"бета:beta": {
			"https://lostfilm.example/4": {"trackerName": "lostfilm", "url": "https://lostfilm.example/4", "title": "Бета", "name": "Бета", "magnet": "magnet:?xt=urn:btih:4", "createTime": now, "updateTime": now, "types": []string{"serial"}},
		},
	} {
		if err := db.SaveBucketUnlocked(key, bucket, time.Now().UTC()); err != nil {
			t.Fatalf("SaveBucket(%s): %v", key, err)
		}
	}

	got, err := db.StatsByTracker(context.Background(), "lostfilm")
	if err != nil {
		t.Fatalf("StatsByTracker: %v", err)
	}
	if got.Total != 3 || got.WithMagnet != 2 || got.WithoutMagnet != 1 {
		t.Errorf("counts = total %d, with %d, without %d; want 3/2/1", got.Total, got.WithMagnet, got.WithoutMagnet)
	}
	if got.KeysCount != 2 || len(got.Keys) != 2 || got.Keys[0] != "альфа:alpha" || got.Keys[1] != "бета:beta" {
		t.Errorf("keys = %v (count %d), want [альфа:alpha бета:beta]", got.Keys, got.KeysCount)
	}
}
