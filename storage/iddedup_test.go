package storage

import (
	"reflect"
	"testing"
)

func TestGetTorrentIDFromURL(t *testing.T) {
	cases := []struct {
		tracker string
		url     string
		want    int
	}{
		{"rutor", "https://rutor.is/torrent/12345/matrix", 12345},
		{"torrentby", "https://torrentby.org/6789/matrix", 6789},
		{"torrentby", "https://torrentby.org/torrent/544/", 544},
		{"megapeer", "https://megapeer.vip/torrent/555", 555},
		{"selezen", "https://selezen.org/relizy-ot-selezen/77-matrix/", 77},
		{"rutor", "", 0},
		{"rutor", "https://rutor.is/torrent/abc", 0},
		{"unknown", "https://rutor.is/torrent/12345/matrix", 0},
	}
	for _, c := range cases {
		if got := GetTorrentIDFromURL(c.tracker, c.url); got != c.want {
			t.Errorf("GetTorrentIDFromURL(%q, %q) = %d, want %d", c.tracker, c.url, got, c.want)
		}
	}
}

func TestFindByTrackerIDMatchesOnlySameTrackerAndNumericID(t *testing.T) {
	bucket := map[string]TorrentDetails{
		"https://rutor.is/torrent/100/old-slug": {
			"trackerName": "rutor",
			"url":         "https://rutor.is/torrent/100/old-slug",
		},
		"https://kinozal.example/details.php?id=100": {
			"trackerName": "kinozal",
		},
	}

	oldURL, ok := FindByTrackerID(bucket, "rutor", "https://rutor.is/torrent/100/new-slug")
	if !ok || oldURL != "https://rutor.is/torrent/100/old-slug" {
		t.Errorf("FindByTrackerID = (%q, %v), want old rutor URL and true", oldURL, ok)
	}

	if oldURL, ok := FindByTrackerID(bucket, "rutor", "https://rutor.is/torrent/200/new-slug"); ok || oldURL != "" {
		t.Errorf("different numeric ID matched: (%q, %v)", oldURL, ok)
	}
	if oldURL, ok := FindByTrackerID(bucket, "rutor", "https://rutor.is/torrent/200/"); ok || oldURL != "" {
		t.Errorf("different numeric ID matched: (%q, %v)", oldURL, ok)
	}

	// Same numeric id under another tracker must not be confused with rutor.
	if oldURL, ok := FindByTrackerID(bucket, "megapeer", "https://megapeer.vip/torrent/100"); ok || oldURL != "" {
		t.Errorf("other tracker matched: (%q, %v)", oldURL, ok)
	}
}

func TestUpdateFullDetailsQualityVoiceLanguageAndSeasons(t *testing.T) {
	t.Run("1080p movie with NBSP size", func(t *testing.T) {
		rec := TorrentDetails{
			"title":       "Matrix (1999) 1080p BDRip",
			"trackerName": "rutor",
			"types":       []string{"movie"},
			"sizeName":    "2\u00a0GB",
		}
		UpdateFullDetails(rec)
		if rec["quality"] != 1080 {
			t.Errorf("quality = %v, want 1080", rec["quality"])
		}
		if rec["videotype"] != "sdr" {
			t.Errorf("videotype = %v, want sdr", rec["videotype"])
		}
		if rec["size"] != int64(2147483648) {
			t.Errorf("size = %v, want 2147483648", rec["size"])
		}
		if _, ok := rec["voices"]; ok {
			t.Errorf("unexpected voices %v", rec["voices"])
		}
		if _, ok := rec["languages"]; ok {
			t.Errorf("unexpected languages %v", rec["languages"])
		}
	})

	t.Run("2160p HDR serial from lostfilm", func(t *testing.T) {
		rec := TorrentDetails{
			"title":       "Дюна 1 сезон (2021) 2160p HDR10",
			"trackerName": "lostfilm",
			"types":       []string{"serial"},
			"sizeName":    "4.5 GB",
		}
		UpdateFullDetails(rec)
		if rec["quality"] != 2160 {
			t.Errorf("quality = %v, want 2160", rec["quality"])
		}
		if rec["videotype"] != "hdr" {
			t.Errorf("videotype = %v, want hdr", rec["videotype"])
		}
		if rec["size"] != int64(4831838208) {
			t.Errorf("size = %v, want 4831838208", rec["size"])
		}
		if got := asStringSlice(rec["voices"]); !contains(got, "LostFilm") {
			t.Errorf("voices = %v, want LostFilm", got)
		}
		if got := asStringSlice(rec["languages"]); !contains(got, "rus") {
			t.Errorf("languages = %v, want rus", got)
		}
		if got := rec["seasons"]; !reflect.DeepEqual(got, []int{1}) {
			t.Errorf("seasons = %v, want [1]", got)
		}
	})

	t.Run("720p dub and voice studio from title", func(t *testing.T) {
		rec := TorrentDetails{
			"title":       "Фильм (2026) 720p дубляж, Горчаков",
			"trackerName": "rutor",
			"types":       []string{"movie"},
		}
		UpdateFullDetails(rec)
		if rec["quality"] != 720 {
			t.Errorf("quality = %v, want 720", rec["quality"])
		}
		voices := asStringSlice(rec["voices"])
		if !contains(voices, "Дубляж") || !contains(voices, "Горчаков") {
			t.Errorf("voices = %v, want Дубляж and Горчаков", voices)
		}
		if langs := asStringSlice(rec["languages"]); !contains(langs, "rus") {
			t.Errorf("languages = %v, want rus", langs)
		}
	})

	t.Run("ukrainian language marker", func(t *testing.T) {
		rec := TorrentDetails{
			"title":       "Фільм (2026) 1080p українськ",
			"trackerName": "rutor",
			"types":       []string{"movie"},
		}
		UpdateFullDetails(rec)
		if langs := asStringSlice(rec["languages"]); !contains(langs, "ukr") {
			t.Errorf("languages = %v, want ukr", langs)
		}
	})

	t.Run("multi season range", func(t *testing.T) {
		rec := TorrentDetails{
			"title":       "Show 1-3 сезон (2024) 720p",
			"trackerName": "rutor",
			"types":       []string{"serial"},
		}
		UpdateFullDetails(rec)
		seasons, ok := rec["seasons"].([]int)
		if !ok {
			t.Fatalf("seasons = %T %v, want []int", rec["seasons"], rec["seasons"])
		}
		got := map[int]bool{}
		for _, s := range seasons {
			got[s] = true
		}
		if len(got) != 3 || !got[1] || !got[2] || !got[3] {
			t.Errorf("seasons = %v, want 1,2,3", seasons)
		}
	})
}

func TestUpdateFullDetailsMinesVoicesFromFFProbe(t *testing.T) {
	SetFFProbeLookup(func(magnet string, types []string) []FFStreamLite {
		if magnet != "magnet:?xt=urn:btih:abc" {
			t.Fatalf("lookup magnet = %q", magnet)
		}
		return []FFStreamLite{
			{CodecType: "video", TagsTitle: "NovaFilm"},
			{CodecType: "audio", TagsTitle: "NovaFilm"},
		}
	})
	defer SetFFProbeLookup(nil)

	rec := TorrentDetails{
		"title":       "Film (2026) 1080p",
		"trackerName": "rutor",
		"types":       []string{"movie"},
		"magnet":      "magnet:?xt=urn:btih:abc",
	}
	UpdateFullDetails(rec)

	if voices := asStringSlice(rec["voices"]); !contains(voices, "NovaFilm") {
		t.Errorf("voices = %v, want NovaFilm from audio stream", voices)
	}
	if langs := asStringSlice(rec["languages"]); !contains(langs, "rus") {
		t.Errorf("languages = %v, want rus from NovaFilm", langs)
	}
}

func TestUpdateFullDetailsSkipsAlreadyProcessedExceptSize(t *testing.T) {
	rec := TorrentDetails{
		"title":       "Changed (2026) 2160p HDR",
		"trackerName": "lostfilm",
		"types":       []string{"serial"},
		"quality":     480,
		"_sn":         "already",
		"_so":         "already",
		"sizeName":    "2 GB",
	}
	UpdateFullDetails(rec)

	if rec["quality"] != 480 {
		t.Errorf("quality = %v, want existing 480 kept", rec["quality"])
	}
	if _, ok := rec["videotype"]; ok {
		t.Error("already-processed row was recomputed")
	}
	if rec["size"] != int64(2147483648) {
		t.Errorf("size = %v, want recomputed 2147483648", rec["size"])
	}
}

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}
