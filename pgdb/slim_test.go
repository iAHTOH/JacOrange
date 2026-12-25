package pgdb

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// The magnet is not a column of torrents any more: every tracker's own string
// lives in jacorange_torrent_sources, and a read rebuilds the canonical one from the
// info-hash, the name and the announce list. The column and its 51 MB of heap
// went away with the 2026-12-25 slimming.
func TestTorrentsTableHasNoMagnetColumn(t *testing.T) {
	db := newTestDB(t)
	var n int
	if err := db.pool.QueryRow(context.Background(), `
		SELECT count(*) FROM information_schema.columns
		 WHERE table_schema = current_schema() AND table_name = 'jacorange_torrents' AND column_name = 'magnet'`).Scan(&n); err != nil {
		t.Fatalf("information_schema: %v", err)
	}
	if n != 0 {
		t.Fatal("jacorange_torrents.magnet is back — it is a derived string, the source rows own the real one")
	}

	// The source's own magnet still has to survive a round trip: the parsers
	// look their own string up in the bucket map to detect a change.
	key, bucket := sampleTorrents()
	if err := db.SaveBucket(key, bucket, time.Now().UTC()); err != nil {
		t.Fatalf("SaveBucket: %v", err)
	}
	got, err := db.OpenRead(key)
	if err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	rec := got["https://tracker.example/1"]
	if rec == nil {
		t.Fatal("record missing")
	}
	magnet, _ := rec["magnet"].(string)
	if !strings.Contains(magnet, "0123456789ABCDEF0123456789ABCDEF01234567") &&
		!strings.Contains(strings.ToLower(magnet), "0123456789abcdef0123456789abcdef01234567") {
		t.Fatalf("magnet = %q, want the source's own string", magnet)
	}
}

// raw_meta keeps what has no column; the search aliases have two (search_name,
// search_orig_name), so a copy must not be written and an old one must be shed.
func TestRawMetaNeverStoresSearchAliases(t *testing.T) {
	db := newTestDB(t)
	key, bucket := sampleTorrents()
	// The map carries _sn/_so the way a legacy bucket did.
	rec := bucket["https://tracker.example/1"]
	rec["_sn"] = "матрица"
	rec["_so"] = "matrix"

	if err := db.SaveBucket(key, bucket, time.Now().UTC()); err != nil {
		t.Fatalf("SaveBucket: %v", err)
	}
	var raw []byte
	if err := db.pool.QueryRow(context.Background(),
		`SELECT raw_meta FROM jacorange_torrents LIMIT 1`).Scan(&raw); err != nil {
		t.Fatalf("select raw_meta: %v", err)
	}
	var meta map[string]any
	if err := json.Unmarshal(raw, &meta); err != nil {
		t.Fatalf("raw_meta is not json: %v", err)
	}
	if _, ok := meta["_sn"]; ok {
		t.Fatalf("_sn leaked into raw_meta: %s", raw)
	}
	if _, ok := meta["_so"]; ok {
		t.Fatalf("_so leaked into raw_meta: %s", raw)
	}
	// Fields that genuinely have no column must still be there.
	if meta["downloadId"] != "dl-1" {
		t.Fatalf("downloadId got lost: %s", raw)
	}
}

// stripMetaAliases is the upgrade path for rows written before the aliases
// became columns: it removes the jsonb copies and touches nothing else.
func TestStripMetaAliases(t *testing.T) {
	db := newTestDB(t)
	key, bucket := sampleTorrents()
	rec := bucket["https://tracker.example/1"]
	rec["_sn"] = "матрица"
	rec["_so"] = "matrix"
	if err := db.SaveBucket(key, bucket, time.Now().UTC()); err != nil {
		t.Fatalf("SaveBucket: %v", err)
	}
	// Pretend the row came from an older build that still wrote the copies.
	ctx := context.Background()
	if _, err := db.pool.Exec(ctx, `
		UPDATE jacorange_torrents SET raw_meta = raw_meta || '{"_sn":"старое","_so":"old"}'::jsonb`); err != nil {
		t.Fatalf("age the row: %v", err)
	}

	if err := db.stripMetaAliases(ctx); err != nil {
		t.Fatalf("stripMetaAliases: %v", err)
	}

	var raw []byte
	if err := db.pool.QueryRow(ctx, `SELECT raw_meta FROM jacorange_torrents LIMIT 1`).Scan(&raw); err != nil {
		t.Fatalf("select raw_meta: %v", err)
	}
	var meta map[string]any
	if err := json.Unmarshal(raw, &meta); err != nil {
		t.Fatalf("raw_meta is not json: %v", err)
	}
	if _, ok := meta["_sn"]; ok {
		t.Fatalf("_sn survived the cleanup: %s", raw)
	}
	if _, ok := meta["_so"]; ok {
		t.Fatalf("_so survived the cleanup: %s", raw)
	}
	if meta["downloadId"] != "dl-1" {
		t.Fatalf("cleanup ate an unrelated key: %s", raw)
	}

	// The columns the aliases were moved to must be untouched.
	var sn, so string
	if err := db.pool.QueryRow(ctx, `SELECT search_name, search_orig_name FROM jacorange_torrents LIMIT 1`).Scan(&sn, &so); err != nil {
		t.Fatalf("select aliases: %v", err)
	}
	if sn == "" || so == "" {
		t.Fatalf("search_name/search_orig_name = %q/%q, want them intact", sn, so)
	}
	// A second run is a no-op.
	if err := db.stripMetaAliases(ctx); err != nil {
		t.Fatalf("second stripMetaAliases: %v", err)
	}
}

// The obsolete indexes must not come back on a fresh database either: the
// migration list is the only thing that creates them.
func TestObsoleteIndexesAbsent(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	for _, idx := range []string{
		"jacorange_torrents_title_trgm_idx", "jacorange_torrents_name_trgm_idx",
		"jacorange_torrents_original_name_trgm_idx", "jacorange_torrents_trackers_idx",
		"jacorange_torrent_sources_topic_url_idx",
	} {
		var name string
		err := db.pool.QueryRow(ctx, `SELECT indexname FROM pg_indexes WHERE indexname = $1`, idx).Scan(&name)
		if err == nil {
			t.Errorf("obsolete index %s exists", name)
		}
	}
	// And the ones the search does use are there.
	for _, idx := range []string{
		"jacorange_torrents_search_name_trgm_idx", "jacorange_torrents_search_orig_name_trgm_idx",
		"jacorange_torrents_search_alias_idx", "jacorange_torrents_seq_id_idx",
	} {
		var name string
		if err := db.pool.QueryRow(ctx, `SELECT indexname FROM pg_indexes WHERE indexname = $1`, idx).Scan(&name); err != nil {
			t.Errorf("index %s is missing: %v", idx, err)
		}
	}
}
