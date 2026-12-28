package search

import (
	"context"
	"testing"
	"time"

	"jacorange/app"
	"jacorange/storage"
)

func TestSearchUsesBatchBucketRead(t *testing.T) {
	cfg := app.DefaultConfig()
	cfg.MergeDuplicates = false
	src := newFakeSource(cfg)
	now := "2026-03-04T05:06:07Z"
	rec := func(title string) storage.TorrentDetails {
		return storage.TorrentDetails{
			"trackerName": "kinozal", "url": "https://example/" + title,
			"title": title, "name": title, "originalname": title,
			"types":      []string{"movie"},
			"magnet":     "magnet:?xt=urn:btih:1111111111111111111111111111111111111111",
			"createTime": now, "updateTime": now,
		}
	}
	info := storage.TorrentInfo{UpdateTime: mustParse(t, now)}
	src.add("alpha:alpha", info, map[string]storage.TorrentDetails{"u1": rec("Alpha")})
	src.add("beta:beta", info, map[string]storage.TorrentDetails{"u2": rec("Beta")})

	items, err := SearchWithContext(context.Background(), src, "Alpha", "", "", 0, 0)
	if err != nil {
		t.Fatalf("SearchWithContext: %v", err)
	}
	if len(items) != 1 || items[0]["title"] != "Alpha" {
		t.Fatalf("items = %#v", items)
	}
	if src.batchCalls != 1 {
		t.Fatalf("OpenReadMany calls = %d, want 1", src.batchCalls)
	}
	if src.reads["alpha:alpha"] == 0 {
		t.Fatal("alpha bucket was not read")
	}
}

func mustParse(t *testing.T, s string) time.Time {
	t.Helper()
	out, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return out
}
