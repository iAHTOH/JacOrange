package storage

import (
	"testing"
	"time"
)

func TestMergeTorrentNewRecordFillsNamesAndSearchKeys(t *testing.T) {
	incoming := TorrentDetails{
		"magnet":      "magnet:?xt=urn:btih:abcdef",
		"types":       []string{"movie"},
		"title":       "  Matrix (1999) 1080p  ",
		"trackerName": "kinozal",
		"sid":         10,
		"empty":       nil,
	}

	res := MergeTorrent(nil, incoming, 0)

	if !res.IsNew || !res.Changed || !res.NeedsFull || !res.TimeUpdated {
		t.Fatalf("new record flags = %+v, want IsNew/Changed/NeedsFull/TimeUpdated", res)
	}
	if got := res.Torrent["name"]; got != "Matrix (1999) 1080p" {
		t.Errorf("name = %v, want trimmed title fallback", got)
	}
	if got := res.Torrent["originalname"]; got != "Matrix (1999) 1080p" {
		t.Errorf("originalname = %v, want name fallback", got)
	}
	if got := res.Torrent["_sn"]; got != "matrix19991080p" {
		t.Errorf("_sn = %v, want matrix19991080p", got)
	}
	if got := res.Torrent["_so"]; got != "matrix19991080p" {
		t.Errorf("_so = %v, want matrix19991080p", got)
	}
	if _, ok := res.Torrent["empty"]; ok {
		t.Error("nil fields must not be copied into the stored record")
	}
	if res.Torrent["magnet"] != "magnet:?xt=urn:btih:abcdef" {
		t.Errorf("magnet changed: %v", res.Torrent["magnet"])
	}
}

func TestMergeTorrentNewRecordWithoutMagnetOrTypesIsRejected(t *testing.T) {
	cases := []TorrentDetails{
		{"types": []string{"movie"}, "title": "Matrix"},
		{"magnet": "magnet:?xt=urn:btih:abcdef", "title": "Matrix"},
	}
	for i, incoming := range cases {
		if res := MergeTorrent(nil, incoming, 0); res.Changed || res.IsNew || res.Torrent != nil {
			t.Errorf("case %d: invalid new record accepted: %+v", i, res)
		}
	}
}

func TestMergeTorrentQuietUpdatesKeepUpdateTime(t *testing.T) {
	const oldUpdate = "2020-01-01T00:00:00Z"
	existing := TorrentDetails{
		"trackerName":  "kinozal",
		"title":        "Matrix (1999) 1080p",
		"name":         "Matrix",
		"originalname": "Matrix",
		"_sn":          "matrix",
		"_so":          "matrix",
		"types":        []string{"movie"},
		"magnet":       "magnet:?xt=urn:btih:old",
		"url":          "https://kinozal.example/t/1",
		"sid":          1,
		"pir":          1,
		"createTime":   "2020-01-01T00:00:00Z",
		"updateTime":   oldUpdate,
		"quality":      1080,
		"videotype":    "sdr",
		"size":         int64(100),
	}
	incoming := TorrentDetails{
		"trackerName":  "kinozal",
		"title":        "Matrix (1999) 1080p",
		"name":         "Matrix",
		"originalname": "Matrix",
		"types":        []string{"movie"},
		"magnet":       "magnet:?xt=urn:btih:old",
		"url":          "https://kinozal.example/t/1",
		"sid":          7,
		"pir":          3,
		"createTime":   "2024-06-01T12:00:00Z",
		"updateTime":   oldUpdate,
	}

	res := MergeTorrent(existing, incoming, 0)

	if !res.Changed {
		t.Fatal("Changed = false, want true for sid/pir/createTime updates")
	}
	if res.TimeUpdated || res.NeedsFull {
		t.Errorf("quiet update flags = %+v, want TimeUpdated=false NeedsFull=false", res)
	}
	if got := res.Torrent["updateTime"]; got != oldUpdate {
		t.Errorf("updateTime = %v, want %s (quiet updates must not bump it)", got, oldUpdate)
	}
	if got := res.Torrent["sid"]; got != 7 {
		t.Errorf("sid = %v, want 7", got)
	}
	if got := res.Torrent["pir"]; got != 3 {
		t.Errorf("pir = %v, want 3", got)
	}
	if got := res.Torrent["createTime"]; got != "2024-06-01T12:00:00Z" {
		t.Errorf("createTime = %v, want newer value", got)
	}
	if _, ok := res.Torrent["quality"]; !ok {
		t.Error("quiet update cleared computed quality field")
	}
}

func TestMergeTorrentSignificantUpdateBumpsTimeAndClearsComputedFields(t *testing.T) {
	const oldUpdate = "2020-01-01T00:00:00Z"
	existing := TorrentDetails{
		"trackerName":        "kinozal",
		"title":              "Matrix (1999) 1080p",
		"name":               "Matrix",
		"originalname":       "Matrix",
		"_sn":                "matrix",
		"_so":                "matrix",
		"types":              []string{"movie"},
		"magnet":             "magnet:?xt=urn:btih:old",
		"url":                "https://kinozal.example/t/1",
		"sizeName":           "1 GB",
		"createTime":         "2020-01-01T00:00:00Z",
		"updateTime":         oldUpdate,
		"quality":            1080,
		"videotype":          "sdr",
		"voices":             []string{"Дубляж"},
		"languages":          []string{"rus"},
		"seasons":            []int{1},
		"size":               int64(100),
		"ffprobe_tryingdata": 3,
	}
	incoming := TorrentDetails{
		"trackerName":  "kinozal",
		"title":        "Matrix Reloaded (2003) 720p",
		"name":         "Matrix Reloaded",
		"originalname": "Matrix Reloaded",
		"types":        []string{"movie", "serial"},
		"magnet":       "magnet:?xt=urn:btih:new",
		"url":          "https://kinozal.example/t/2",
		"sizeName":     "2 GB",
		"createTime":   "2024-06-01T12:00:00Z",
		"updateTime":   oldUpdate,
	}

	before := time.Now().Add(-time.Second)
	res := MergeTorrent(existing, incoming, 0)
	after := time.Now().Add(time.Second)

	if !res.Changed || !res.NeedsFull || !res.TimeUpdated {
		t.Fatalf("flags = %+v, want Changed/NeedsFull/TimeUpdated", res)
	}
	updated, ok := ParseTime(asString(res.Torrent["updateTime"]))
	if !ok {
		t.Fatalf("updateTime = %v, not parseable", res.Torrent["updateTime"])
	}
	if updated.Before(before) || updated.After(after) {
		t.Errorf("updateTime = %v, want current time", updated)
	}
	if got := res.Torrent["ffprobe_tryingdata"]; asInt(got) != 0 {
		t.Errorf("ffprobe_tryingdata = %v, want reset to 0", got)
	}
	for _, field := range []string{"quality", "videotype", "voices", "languages", "seasons", "size"} {
		if _, ok := res.Torrent[field]; ok {
			t.Errorf("computed field %q was not cleared for recomputation", field)
		}
	}
	if got := res.Torrent["_sn"]; got != "matrixreloaded" {
		t.Errorf("_sn = %v, want matrixreloaded", got)
	}
	if got := res.Torrent["_so"]; got != "matrixreloaded" {
		t.Errorf("_so = %v, want matrixreloaded", got)
	}
	if got := res.Torrent["url"]; got != "https://kinozal.example/t/2" {
		t.Errorf("url = %v, want updated URL", got)
	}
}

func TestMergeTorrentResetsFfprobeAttemptsWhenSeedersAppear(t *testing.T) {
	existing := TorrentDetails{
		"trackerName":        "kinozal",
		"title":              "Matrix",
		"name":               "Matrix",
		"originalname":       "Matrix",
		"_sn":                "matrix",
		"_so":                "matrix",
		"types":              []string{"movie"},
		"magnet":             "magnet:?xt=urn:btih:x",
		"url":                "https://kinozal.example/t/1",
		"sid":                0,
		"ffprobe_tryingdata": 5,
		"updateTime":         "2020-01-01T00:00:00Z",
	}
	incoming := TorrentDetails{
		"types":  []string{"movie"},
		"magnet": "magnet:?xt=urn:btih:x",
		"sid":    2,
	}

	res := MergeTorrent(existing, incoming, 5)

	if got := asInt(res.Torrent["ffprobe_tryingdata"]); got != 0 {
		t.Errorf("ffprobe_tryingdata = %v, want 0 once seeders became available", got)
	}
	if res.TimeUpdated {
		t.Error("sid change alone must stay quiet")
	}
}
