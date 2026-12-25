package pgdb

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"jacorange/core"
	"jacorange/storage"
)

// A record of a bucket must survive the trip into the table and back without
// losing anything a parser or a client looks at, and the two search aliases
// must come back from the bucket key rather than from a stale copy in
// raw_meta.
func TestRowMapRoundTrip(t *testing.T) {
	now := time.Now().UTC()
	ts := now.Format(time.RFC3339Nano)
	key := "матрица:matrix"
	rec := storage.TorrentDetails{
		"trackerName":  "rutracker",
		"url":          "https://tracker.example/1",
		"title":        "Матрица (1999) BDRip 1080p",
		"name":         "Матрица",
		"originalname": "The Matrix",
		"relased":      1999,
		"size":         float64(8_000_000_000),
		"sizeName":     "7.45 GB",
		"createTime":   ts,
		"updateTime":   ts,
		"sid":          100,
		"pir":          10,
		"magnet":       "magnet:?xt=urn:btih:0123456789ABCDEF0123456789ABCDEF01234567",
		"videotype":    "BDRip",
		"quality":      1080,
		"voices":       []string{"lostfilm", "дубляж"},
		"seasons":      []int{1, 2},
		"languages":    []string{"ru", "en"},
		"types":        []string{"movie"},
		"kp_id":        "1234",
		"imdb_id":      "tt0133093",
		"downloadId":   "dl-1",
		"_sn":          "stale-alias",
		"_so":          "stale-orig",
	}

	r := rowFromMap(key, rec["url"].(string), rec, now)
	if r.ID != core.MD5("https://tracker.example/1") {
		t.Fatalf("id = %q, want md5 of the url", r.ID)
	}
	if len(r.Btih) != 20 {
		t.Fatalf("btih not decoded from the magnet: %v", r.Btih)
	}
	// _sn/_so are the bucket key, never a raw_meta key.
	var meta map[string]any
	if err := json.Unmarshal(r.RawMeta, &meta); err != nil {
		t.Fatalf("raw_meta: %v", err)
	}
	for _, k := range []string{"_sn", "_so", "title", "originalname", "magnet", "url", "trackerName"} {
		if _, ok := meta[k]; ok {
			t.Errorf("raw_meta must not carry %q: %#v", k, meta)
		}
	}
	if meta["name"] != "Матрица" || meta["downloadId"] != "dl-1" {
		t.Errorf("raw_meta lost a field: %#v", meta)
	}

	back := r.toMap()
	for _, k := range []string{"trackerName", "url", "title", "name", "originalname",
		"magnet", "videotype", "kp_id", "imdb_id", "sizeName", "downloadId", "_sn", "_so"} {
		if asString(back[k]) != asString(rec[k]) && k != "_sn" && k != "_so" {
			t.Errorf("%s = %#v, want %#v", k, back[k], rec[k])
		}
	}
	if back["_sn"] != "матрица" || back["_so"] != "matrix" {
		t.Errorf("aliases must come from the bucket key, got %#v / %#v", back["_sn"], back["_so"])
	}
	if v, ok := back["relased"].(int); !ok || v != 1999 {
		t.Errorf("relased = %#v", back["relased"])
	}
	if v, ok := back["size"].(float64); !ok || v != 8_000_000_000 {
		t.Errorf("size = %#v", back["size"])
	}
	if v, ok := back["sid"].(int); !ok || v != 100 {
		t.Errorf("sid = %#v", back["sid"])
	}
	if v, ok := back["voices"].([]string); !ok || len(v) != 2 {
		t.Errorf("voices = %#v", back["voices"])
	}
	if v, ok := back["languages"].([]string); !ok || len(v) != 2 {
		t.Errorf("languages = %#v", back["languages"])
	}
	if v, ok := back["seasons"].([]int); !ok || len(v) != 2 {
		t.Errorf("seasons = %#v", back["seasons"])
	}
	if back["createTime"] != ts {
		t.Errorf("createTime = %#v, want %s", back["createTime"], ts)
	}
}

// A record without a magnet is perfectly storable now (the flat table keys on
// the url, not on the info-hash); btih stays NULL and the search still finds
// it through the bucket key.
func TestRowWithoutMagnetHasNoBtih(t *testing.T) {
	now := time.Now().UTC()
	r := rowFromMap("матрица:matrix", "https://tracker.example/2",
		storage.TorrentDetails{"title": "Матрица", "url": "https://tracker.example/2"}, now)
	if r.Btih != nil {
		t.Fatalf("btih = %v, want nil", r.Btih)
	}
	if r.UpdateTime == nil || !r.UpdateTime.Equal(now) {
		t.Fatalf("update_time fallback = %v, want %v", r.UpdateTime, now)
	}
}

// The list of keys the brief gives a column must not drift from the columns
// themselves: a key missing here would be written into raw_meta and read back
// as a stale copy of the column.
func TestColumnKeysMatchTheTable(t *testing.T) {
	for _, k := range []string{"trackerName", "url", "title", "originalname", "relased",
		"size", "createTime", "updateTime", "sid", "pir", "magnet", "videotype", "quality",
		"voices", "seasons", "kp_id", "imdb_id", "types"} {
		if _, ok := columnKeys[k]; !ok {
			t.Errorf("column key %q is not in columnKeys", k)
		}
	}
	if len(columnKeys) != 20 {
		t.Errorf("columnKeys has %d entries, want 20", len(columnKeys))
	}
}

// rowContentEqual is what decides whether a p2p write bumps seq_id, so it has
// to ignore the quiet fields (seeder counts, timestamps) and notice everything
// else.
func TestRowContentEqualQuietFields(t *testing.T) {
	now := time.Now().UTC()
	base := rowFromMap("матрица:matrix", "https://tracker.example/1",
		storage.TorrentDetails{
			"title":       "Матрица (1999)",
			"url":         "https://tracker.example/1",
			"magnet":      "magnet:?xt=urn:btih:0123456789ABCDEF0123456789ABCDEF01234567",
			"sid":         10,
			"trackerName": "rutracker",
		}, now)

	quieter := base
	quieter.Sid = 99
	later := now.Add(time.Hour)
	quieter.UpdateTime = &later
	if !rowContentEqual(base, quieter) {
		t.Fatal("seeder count and timestamps must not count as a content change")
	}

	changed := base
	changed.Title = "Матрица (1999) 4K"
	if rowContentEqual(base, changed) {
		t.Fatal("a new title is a content change")
	}

	metaChanged := base
	metaChanged.RawMeta = []byte(`{"name":"Матрица","ffprobe":{"duration":1}}`)
	if rowContentEqual(base, metaChanged) {
		t.Fatal("a new raw_meta key is a content change")
	}
	// Key order in raw_meta is not a change.
	if !rowContentEqual(metaChanged, func() row {
		c := metaChanged
		c.RawMeta = []byte(`{ "ffprobe": {"duration": 1}, "name": "Матрица" }`)
		return c
	}()) {
		t.Fatal("raw_meta key order must not count as a change")
	}
}

// The bucket key is "sn:so" and a search alias never contains a colon
// (core.SearchName strips punctuation), which is what lets MatchingKeys split
// the key by position.
func TestBucketKeyHasNoInnerColon(t *testing.T) {
	sn := core.SearchName("Матрица: Перезагрузка (2003)")
	if strings.Contains(sn, ":") {
		t.Fatalf("SearchName kept a colon: %q", sn)
	}
	key := torrentKey(sn, "matrix")
	a, b := bucketKeyParts(key)
	if a != sn || b != "matrix" {
		t.Fatalf("bucketKeyParts(%q) = %q, %q", key, a, b)
	}
}
