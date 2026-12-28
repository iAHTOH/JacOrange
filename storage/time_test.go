package storage

import (
	"testing"
	"time"
)

func TestFileTimeConversions(t *testing.T) {
	unixEpoch := time.Unix(0, 0).UTC()
	if got := ToFileTimeUTC(unixEpoch); got != 116444736000000000 {
		t.Errorf("ToFileTimeUTC(unix epoch) = %d, want 116444736000000000", got)
	}
	if got := ToFileTimeUTC(time.Time{}); got != 0 {
		t.Errorf("ToFileTimeUTC(zero) = %d, want 0", got)
	}
	// Old C# ticks around 2026 are shifted to Windows FILETIME by ~5.049e17.
	const csharpTicks = int64(639000000000000000)
	if got := NormalizeFileTime(csharpTicks); got != csharpTicks-504911232000000000 {
		t.Errorf("NormalizeFileTime = %d", got)
	}
	if got := NormalizeFileTime(134000000000000000); got != 134000000000000000 {
		t.Errorf("NormalizeFileTime changed a correct Windows FILETIME: %d", got)
	}

	ft := ToFileTimeUTC(time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC))
	next := SyncFileTime(ft)
	if next <= ft {
		t.Fatalf("SyncFileTime(%d) = %d, want strictly greater", ft, next)
	}
	if float64(next) == float64(ft) {
		t.Errorf("SyncFileTime(%d) is not distinct as float64", ft)
	}
}

func TestTorrentTimeAndParseTime(t *testing.T) {
	rec := TorrentDetails{"createTime": "2026-03-04T05:06:07Z"}
	got := TorrentTime(rec, "createTime")
	want := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	if !got.Equal(want) {
		t.Errorf("TorrentTime = %v, want %v", got, want)
	}
	if tm, ok := ParseTime("2026-03-04T05:06:07"); !ok || !tm.Equal(want) {
		t.Errorf("ParseTime = (%v, %v), want %v, true", tm, ok, want)
	}
	if _, ok := ParseTime("not-a-time"); ok {
		t.Error("ParseTime accepted garbage")
	}
}

func TestTorrentRecordRoundTrip(t *testing.T) {
	rec := TorrentRecord{
		TrackerName:  "kinozal",
		Types:        []string{"movie"},
		URL:          "https://kinozal.example/t/1",
		Title:        "Matrix (1999)",
		Sid:          10,
		Pir:          2,
		SizeName:     "2 GB",
		Size:         2147483648,
		Magnet:       "magnet:?xt=urn:btih:abc",
		CreateTime:   "2026-03-04T05:06:07Z",
		UpdateTime:   "2026-03-04T05:06:07Z",
		Name:         "Matrix",
		OriginalName: "Matrix",
		Relased:      1999,
		Quality:      1080,
		Languages:    "rus",
		FFProbe:      map[string]any{"audio": "rus"},
	}

	m := rec.ToMap()
	back := RecordFromMap(m)
	if back.TrackerName != rec.TrackerName || back.Title != rec.Title || back.Sid != 10 || back.Pir != 2 ||
		back.Size != 2147483648 || back.Relased != 1999 || back.Quality != 1080 || back.Languages != "rus" {
		t.Errorf("round trip lost fields:\n got=%+v\nwant=%+v", back, rec)
	}
	if len(back.Types) != 1 || back.Types[0] != "movie" {
		t.Errorf("types = %v, want [movie]", back.Types)
	}
	if back.FFProbe == nil {
		t.Error("ffprobe lost in round trip")
	}
}
