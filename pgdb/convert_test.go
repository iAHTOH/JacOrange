package pgdb

import (
	"testing"
	"time"

	"jacorange/core"
	"jacorange/filedb"
)

// parserRecord is a record as the parsers hand it over: strings for times, an
// int size, tracker-specific extras in the map.
func parserRecord() filedb.TorrentDetails {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	return filedb.TorrentDetails{
		"trackerName":  "rutracker",
		"url":          "https://rutracker.example/forum/viewtopic.php?t=1",
		"title":        "Матрица (1999) BDRip 1080p",
		"name":         "Матрица",
		"originalname": "The Matrix",
		"relased":      1999,
		"size":         7_999_376_588,
		"sizeName":     "7.45 GB",
		"createTime":   now,
		"updateTime":   now,
		"sid":          100,
		"pir":          10,
		"magnet":       "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567&tr=udp%3A%2F%2Ftr.rutracker.example%3A80",
		"videotype":    "sdr",
		"quality":      1080,
		"voices":       []string{"LostFilm"},
		"seasons":      []int{1, 2},
		"languages":    []string{"ru", "en"},
		"types":        []string{"movie"},
		"kp_id":        "4368585",
		"imdb_id":      "tt0133093",
		"downloadId":   "dl-1",
		"_sn":          "матрица",
		"_so":          "matrix",
	}
}

// A record must survive the trip into the btih row and back with every field a
// parser put into it: the parser's own merge (shared with the file backend)
// compares the incoming map with the stored one, and a field that disappears on
// the way back makes it rewrite rows that did not change.
func TestConvertRoundTrip(t *testing.T) {
	orig := parserRecord()
	rec, sources, err := recordFromDetails(orig["url"].(string), orig, time.Time{})
	if err != nil {
		t.Fatalf("recordFromDetails: %v", err)
	}
	if len(sources) != 1 || sources[0].tracker != "rutracker" || sources[0].topicURL == "" {
		t.Fatalf("sources = %#v", sources)
	}
	if rec.Magnet != orig["magnet"] {
		t.Fatalf("magnet was not kept on the record: %q", rec.Magnet)
	}
	back := detailsFromRecord(rec, &sources[0], nil)

	for _, key := range []string{
		"trackerName", "url", "title", "name", "originalname", "relased", "sizeName",
		"createTime", "updateTime", "sid", "pir", "magnet", "videotype", "quality",
		"kp_id", "imdb_id", "downloadId", "_sn", "_so",
	} {
		if asString(back[key]) != asString(orig[key]) {
			t.Fatalf("%s did not round-trip: %#v → %#v", key, orig[key], back[key])
		}
	}
	if asInt(back["quality"]) != 1080 || asInt(back["relased"]) != 1999 {
		t.Fatalf("numbers did not round-trip: %#v", back)
	}
	if asInt64(back["size"]) != 7_999_376_588 {
		t.Fatalf("size = %#v", back["size"])
	}
	if got := asStringSlice(back["voices"]); len(got) != 1 || got[0] != "LostFilm" {
		t.Fatalf("voices = %#v", back["voices"])
	}
	if got := asIntSlice(back["seasons"]); len(got) != 2 || got[1] != 2 {
		t.Fatalf("seasons = %#v", back["seasons"])
	}
	if got := asStringSlice(back["types"]); len(got) != 1 || got[0] != "movie" {
		t.Fatalf("types = %#v", back["types"])
	}
}

// Account credentials never leave the machine: a magnet that carries a passkey
// in its announce URL is stored, searched and exported with that URL stripped.
func TestConvertStripsPasskeyAnnounces(t *testing.T) {
	rec := parserRecord()
	rec["magnet"] = "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567" +
		"&tr=http%3A%2F%2Fbt.t-ru.org%2Fann%3Fmagnet&tr=http%3A%2F%2Fdl.kinozal.tv%2Fannounce.php%3Fuk%3Ddeadbeefcafe1234567890abcdef1234"
	r, _, err := recordFromDetails(rec["url"].(string), rec, time.Time{})
	if err != nil {
		t.Fatalf("recordFromDetails: %v", err)
	}
	// The URL itself survives (a private tracker's announce is still a useful
	// hint for the client), its credential does not.
	want := []string{"http://bt.t-ru.org/ann?magnet", "http://dl.kinozal.tv/announce.php"}
	if len(r.Trackers) != len(want) {
		t.Fatalf("trackers = %#v", r.Trackers)
	}
	for i, w := range want {
		if r.Trackers[i] != w {
			t.Fatalf("trackers[%d] = %q, want %q", i, r.Trackers[i], w)
		}
	}
	// Only the open tracker may be published into the DHT.
	if pub := core.PublicAnnounces(r.Trackers); len(pub) != 1 || pub[0] != want[0] {
		t.Fatalf("public announces = %#v", pub)
	}
	// A record the store read back must not hand the credential to a client
	// either: the built magnet carries the cleaned list only.
	back := detailsFromRecord(r, nil, nil)
	magnet := asString(back["magnet"])
	if magnet == "" {
		t.Fatal("no magnet built for a record without a tracker row")
	}
	for _, banned := range []string{"uk=", "deadbeef"} {
		if containsSubstring(magnet, banned) {
			t.Fatalf("magnet %q leaked %q", magnet, banned)
		}
	}
}

func containsSubstring(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
