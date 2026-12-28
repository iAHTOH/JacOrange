package pgdb

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"jacorange/app"
	"jacorange/storage"
)

// newTestDB connects to the database named by JACORANGE_PG_DSN and wipes the
// torrents table. Tests that need PostgreSQL are skipped when the variable is
// unset, so `go test ./...` stays hermetic on a machine without a server.
func newTestDB(t *testing.T) *DB {
	t.Helper()
	dsn := os.Getenv("JACORANGE_PG_DSN")
	if dsn == "" {
		t.Skip("JACORANGE_PG_DSN is not set — skipping PostgreSQL integration test")
	}
	cfg := app.DefaultConfig()
	cfg.Postgres.DSN = dsn
	cfg.Postgres.MaxConns = 5
	db, err := Open(cfg, t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := db.pool.Exec(context.Background(), `DELETE FROM torrents`); err != nil {
		db.Close()
		t.Fatalf("clean table: %v", err)
	}
	db.invalidateMaster()
	t.Cleanup(db.Close)
	return db
}

func sampleTorrents() (string, map[string]storage.TorrentDetails) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	key := "матрица:matrix"
	bucket := map[string]storage.TorrentDetails{
		"https://tracker.example/1": {
			"trackerName":  "rutracker",
			"url":          "https://tracker.example/1",
			"title":        "Матрица (1999) BDRip 1080p",
			"name":         "Матрица",
			"originalname": "The Matrix",
			"relased":      1999,
			"size":         float64(8_000_000_000),
			"sizeName":     "7.45 GB",
			"createTime":   now,
			"updateTime":   now,
			"sid":          100,
			"pir":          10,
			"magnet":       "magnet:?xt=urn:btih:0123456789ABCDEF0123456789ABCDEF01234567",
			"videotype":    "BDRip",
			"quality":      1080,
			"voices":       []string{"lostfilm", "дубляж"},
			"seasons":      []int{1, 2},
			"languages":    []string{"ru", "en"},
			"types":        []string{"movie"},
			"downloadId":   "dl-1",
			"_sn":          "матрица",
			"_so":          "matrix",
		},
	}
	return key, bucket
}

func TestPGDBBucketRoundTrip(t *testing.T) {
	db := newTestDB(t)
	key, bucket := sampleTorrents()

	if err := db.SaveBucket(key, bucket, time.Now().UTC()); err != nil {
		t.Fatalf("SaveBucket: %v", err)
	}
	got, err := db.OpenRead(key)
	if err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("bucket size = %d, want 1", len(got))
	}
	rec := got["https://tracker.example/1"]
	if rec == nil {
		t.Fatal("record missing")
	}
	if rec["trackerName"] != "rutracker" || rec["name"] != "Матрица" || rec["originalname"] != "The Matrix" {
		t.Fatalf("strings did not round-trip: %#v", rec)
	}
	if v, ok := rec["relased"].(int); !ok || v != 1999 {
		t.Fatalf("relased = %#v", rec["relased"])
	}
	// size is recomputed from sizeName by UpdateFullDetails ("7.45 GB"), the
	// same value the file backend stores — so it is compared by magnitude.
	if v, ok := rec["size"].(float64); !ok || v < 7_900_000_000 || v > 8_100_000_000 {
		t.Fatalf("size = %#v", rec["size"])
	}
	if rec["downloadId"] != "dl-1" {
		t.Fatalf("raw_meta field did not round-trip: %#v", rec["downloadId"])
	}
	voices, ok := rec["voices"].([]string)
	if !ok || len(voices) != 2 || voices[0] != "lostfilm" {
		t.Fatalf("voices = %#v", rec["voices"])
	}
	seasons, ok := rec["seasons"].([]int)
	if !ok || len(seasons) != 2 || seasons[1] != 2 {
		t.Fatalf("seasons = %#v", rec["seasons"])
	}
	// UpdateFullDetails must have derived the same fields the file backend does.
	if rec["_sn"] != "матрица" || rec["_so"] != "matrix" {
		t.Fatalf("_sn/_so did not round-trip: %#v / %#v", rec["_sn"], rec["_so"])
	}
	if v, _ := rec["quality"].(int); v != 1080 {
		t.Fatalf("quality = %#v, want 1080", rec["quality"])
	}
}

func TestPGDBUpsertDedup(t *testing.T) {
	db := newTestDB(t)
	key, bucket := sampleTorrents()
	if err := db.SaveBucket(key, bucket, time.Now().UTC()); err != nil {
		t.Fatalf("SaveBucket: %v", err)
	}
	// Same URL re-announced by a second tracker with fresh stats: one row, new
	// values, and update_time never moves backwards.
	rec := bucket["https://tracker.example/1"]
	rec["sid"] = 250
	rec["trackerName"] = "kinozal"
	oldUpdate := rec["updateTime"]
	rec["updateTime"] = time.Now().UTC().Add(time.Hour).Format(time.RFC3339Nano)
	if err := db.SaveBucket(key, bucket, time.Now().UTC()); err != nil {
		t.Fatalf("SaveBucket second: %v", err)
	}
	var count int
	if err := db.pool.QueryRow(context.Background(), `SELECT count(*) FROM torrents`).Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 1 {
		t.Fatalf("rows = %d, want 1 (ON CONFLICT (url) must dedup)", count)
	}
	got, err := db.OpenRead(key)
	if err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	gotRec := got["https://tracker.example/1"]
	if v, _ := gotRec["sid"].(int); v != 250 {
		t.Fatalf("sid = %#v, want 250", gotRec["sid"])
	}
	if gotRec["trackerName"] != "kinozal" {
		t.Fatalf("trackerName = %#v", gotRec["trackerName"])
	}
	// A backwards update_time must not win.
	rec["updateTime"] = oldUpdate
	if err := db.SaveBucket(key, bucket, time.Now().UTC()); err != nil {
		t.Fatalf("SaveBucket third: %v", err)
	}
	got2, _ := db.OpenRead(key)
	if got2["https://tracker.example/1"]["updateTime"] == oldUpdate {
		t.Fatal("update_time moved backwards")
	}
}

func TestPGDBDeleteRemovedRecords(t *testing.T) {
	db := newTestDB(t)
	key, bucket := sampleTorrents()
	bucket["https://tracker.example/2"] = storage.TorrentDetails{
		"trackerName": "kinozal",
		"url":         "https://tracker.example/2",
		"title":       "Матрица (1999) HDRip",
		"name":        "Матрица",
		"relased":     1999,
		"types":       []string{"movie"},
		"magnet":      "magnet:?xt=urn:btih:FEDCBA9876543210FEDCBA9876543210FEDCBA98",
	}
	if err := db.SaveBucket(key, bucket, time.Now().UTC()); err != nil {
		t.Fatalf("SaveBucket: %v", err)
	}
	if got, _ := db.OpenRead(key); len(got) != 2 {
		t.Fatalf("bucket = %d, want 2", len(got))
	}
	delete(bucket, "https://tracker.example/2")
	if err := db.SaveBucket(key, bucket, time.Now().UTC()); err != nil {
		t.Fatalf("SaveBucket after delete: %v", err)
	}
	got, _ := db.OpenRead(key)
	if len(got) != 1 {
		t.Fatalf("bucket after delete = %d, want 1", len(got))
	}
	if _, err := db.OpenRead("нет:такого"); err == nil {
		t.Fatal("OpenRead of a missing bucket should fail like the file backend")
	}
	if b, err := db.OpenReadOrEmpty("нет:такого"); err != nil || len(b) != 0 {
		t.Fatalf("OpenReadOrEmpty = %v, %v", b, err)
	}
}

func TestPGDBMasterAndMatching(t *testing.T) {
	db := newTestDB(t)
	key, bucket := sampleTorrents()
	if err := db.SaveBucket(key, bucket, time.Now().UTC()); err != nil {
		t.Fatalf("SaveBucket: %v", err)
	}
	if err := db.RebuildIndexes(); err != nil {
		t.Fatalf("RebuildIndexes: %v", err)
	}
	master := db.MasterEntries()
	if len(master) != 1 {
		t.Fatalf("master entries = %d, want 1", len(master))
	}
	if _, ok := master[key]; !ok {
		t.Fatalf("master key %q missing: %#v", key, master)
	}
	if entries := db.OrderedMasterEntries(); len(entries) != 1 || entries[0].Key != key {
		t.Fatalf("ordered = %#v", entries)
	}
	if db.LastUpdateDB() == "01.01.2000 01:01" {
		t.Fatal("LastUpdateDB returned the empty sentinel")
	}
	// Exact alias match.
	keys := db.MatchingKeys([]string{"матрица"}, false, 0)
	if _, ok := keys[key]; !ok {
		t.Fatalf("exact MatchingKeys = %#v", keys)
	}
	// Prefix and substring search on the alias.
	if got := db.MatchingKeys([]string{"матри"}, true, 0); len(got) != 1 {
		t.Fatalf("prefix MatchingKeys = %#v", got)
	}
	if got := db.MatchingKeys([]string{"атриц"}, true, 0); len(got) != 1 {
		t.Fatalf("substring MatchingKeys = %#v", got)
	}
	if got := db.MatchingKeys([]string{"нетакого"}, true, 0); len(got) != 0 {
		t.Fatalf("unexpected matches: %#v", got)
	}
	fast := db.FastDB()
	if len(fast["matrix"]) != 1 {
		t.Fatalf("FastDB = %#v", fast)
	}
}

func TestPGDBSearchAndTorrentsSearch(t *testing.T) {
	db := newTestDB(t)
	key, bucket := sampleTorrents()
	if err := db.SaveBucket(key, bucket, time.Now().UTC()); err != nil {
		t.Fatalf("SaveBucket: %v", err)
	}
	res, err := db.Search("", "Матрица", "", 1999, 1)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(res) != 1 {
		t.Fatalf("Search results = %d, want 1", len(res))
	}
	items, err := db.TorrentsSearch(storage.TorrentsParams{Search: "матрица"})
	if err != nil {
		t.Fatalf("TorrentsSearch: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("TorrentsSearch results = %d, want 1", len(items))
	}
	jr, err := db.JackettSearch(storage.SearchParams{Query: "матрица"})
	if err != nil {
		t.Fatalf("JackettSearch: %v", err)
	}
	if len(jr.Results) != 1 {
		t.Fatalf("JackettSearch results = %d, want 1", len(jr.Results))
	}
}

func TestPGDBMaintenancePaths(t *testing.T) {
	db := newTestDB(t)
	key, bucket := sampleTorrents()
	if err := db.SaveBucket(key, bucket, time.Now().UTC()); err != nil {
		t.Fatalf("SaveBucket: %v", err)
	}
	if report := db.FindCorrupt(5); report["ok"] != true {
		t.Fatalf("FindCorrupt = %#v", report)
	}
	if report := db.FindDuplicateKeys("", true); report["ok"] != true {
		t.Fatalf("FindDuplicateKeys = %#v", report)
	}
	if report := db.FindEmptySearchFields(5); report["ok"] != true {
		t.Fatalf("FindEmptySearchFields = %#v", report)
	}
	if n, _, err := db.RemoveNullValues(); err != nil || n != 0 {
		t.Fatalf("RemoveNullValues = %d, %v", n, err)
	}
	x := bucket["https://tracker.example/1"]
	x["updateTime"] = time.Now().UTC().Format(time.RFC3339Nano)
	if err := db.SaveBucket(key, bucket, time.Now().UTC()); err != nil {
		t.Fatalf("SaveBucket for ffprobe: %v", err)
	}
	magnet := x["magnet"].(string)
	if k := db.FindTorrentKeyByMagnet(magnet); k != key {
		t.Fatalf("FindTorrentKeyByMagnet = %q, want %q", k, key)
	}
	if err := db.UpdateTorrentFfprobeInfo(key, magnet, 1, map[string]any{"duration": 123.0}, []string{"Russian", "russian"}); err != nil {
		t.Fatalf("UpdateTorrentFfprobeInfo: %v", err)
	}
	got, _ := db.OpenRead(key)
	rec := got["https://tracker.example/1"]
	if v, _ := rec["ffprobe_tryingdata"].(float64); v != 1 {
		if v2, ok := rec["ffprobe_tryingdata"].(int); !ok || v2 != 1 {
			t.Fatalf("ffprobe_tryingdata = %#v", rec["ffprobe_tryingdata"])
		}
	}
	if langs, ok := rec["languages"].([]string); !ok || len(langs) != 1 || langs[0] != "russian" {
		t.Fatalf("languages = %#v", rec["languages"])
	}
	if _, ok := rec["ffprobe"].(map[string]any); !ok {
		t.Fatalf("ffprobe = %#v", rec["ffprobe"])
	}
}

// The flat table keeps one row per tracker posting, but a client must still
// see one item per release: two trackers carrying the same magnet are folded on
// the way out and the item names both of them.
func TestPGDBCrossTrackerDedupInSearch(t *testing.T) {
	db := newTestDB(t)
	key, bucket := sampleTorrents()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	bucket["https://tracker.example/2"] = storage.TorrentDetails{
		"trackerName": "kinozal",
		"url":         "https://tracker.example/2",
		"title":       "Матрица (1999) BDRip 1080p",
		"name":        "Матрица",
		"relased":     1999,
		"createTime":  now,
		"updateTime":  now,
		"magnet":      bucket["https://tracker.example/1"]["magnet"],
		"types":       []string{"movie"},
	}
	if err := db.SaveBucket(key, bucket, time.Now().UTC()); err != nil {
		t.Fatalf("SaveBucket: %v", err)
	}
	// Both postings are stored...
	var rows int
	if err := db.pool.QueryRow(context.Background(), `SELECT count(*) FROM torrents`).Scan(&rows); err != nil {
		t.Fatalf("count: %v", err)
	}
	if rows != 2 {
		t.Fatalf("rows = %d, want 2", rows)
	}
	// ...and the client sees one item naming both trackers.
	items, err := db.TorrentsSearch(storage.TorrentsParams{Search: "матрица"})
	if err != nil {
		t.Fatalf("TorrentsSearch: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("items = %d, want 1 (folded by info-hash)", len(items))
	}
	trackers := asString(items[0]["trackerName"])
	if !strings.Contains(trackers, "rutracker") || !strings.Contains(trackers, "kinozal") {
		t.Fatalf("trackerName = %q, want both trackers", trackers)
	}
	magnet := asString(items[0]["magnet"])
	if !strings.HasPrefix(magnet, "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567") {
		t.Fatalf("magnet = %q", magnet)
	}
}

func TestPGDBOpenReadMany(t *testing.T) {
	db := newTestDB(t)
	key1, bucket1 := sampleTorrents()
	if err := db.SaveBucket(key1, bucket1, time.Now().UTC()); err != nil {
		t.Fatalf("SaveBucket key1: %v", err)
	}
	key2 := "бета:beta"
	bucket2 := map[string]storage.TorrentDetails{
		"https://tracker.example/2": {
			"trackerName": "kinozal", "url": "https://tracker.example/2",
			"title": "Бета", "name": "Бета", "originalname": "Beta",
			"magnet": "magnet:?xt=urn:btih:FEDCBA9876543210FEDCBA9876543210FEDCBA98",
			"types":  []string{"movie"},
		},
	}
	if err := db.SaveBucket(key2, bucket2, time.Now().UTC()); err != nil {
		t.Fatalf("SaveBucket key2: %v", err)
	}
	got, err := db.OpenReadMany(context.Background(), []string{key1, key2, "missing:missing"})
	if err != nil {
		t.Fatalf("OpenReadMany: %v", err)
	}
	if len(got) != 2 || len(got[key1]) != 1 || len(got[key2]) != 1 {
		t.Fatalf("OpenReadMany result = %+v", got)
	}
	if _, exists := got["missing:missing"]; exists {
		t.Fatal("missing key should be omitted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := db.OpenReadMany(ctx, []string{key1}); err == nil {
		t.Fatal("cancelled context should fail OpenReadMany")
	}
}
