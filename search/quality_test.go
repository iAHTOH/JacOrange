package search

import (
	"reflect"
	"testing"
	"time"

	"jacorange/app"
	"jacorange/storage"
)

func TestQualitysWithAggregatesByTitleAndYear(t *testing.T) {
	cfg := app.DefaultConfig()
	cfg.MaxReadFile = 200
	src := newFakeSource(cfg)
	key := "matrix:matrix"
	bucket := map[string]storage.TorrentDetails{
		"https://selezen.example/1": {
			"trackerName": "selezen", "name": "Matrix", "originalname": "Matrix",
			"types": []string{"movie"}, "relased": 1999, "quality": 1080,
			"languages":  []string{"rus"},
			"createTime": "2020-01-01T00:00:00Z", "updateTime": "2026-01-02T00:00:00Z",
		},
		"https://kinozal.example/2": {
			"trackerName": "kinozal", "name": "Matrix", "originalname": "Matrix",
			"types": []string{"movie", "serial"}, "relased": 1999, "quality": 720,
			"languages":  []string{"eng"},
			"createTime": "2019-01-01T00:00:00Z", "updateTime": "2026-01-03T00:00:00Z",
		},
		// Not eligible: sport.
		"https://selezen.example/sport": {
			"trackerName": "selezen", "name": "Matrix", "originalname": "Matrix",
			"types": []string{"sport"}, "relased": 1999, "quality": 1080,
		},
		// Not eligible: no release year.
		"https://selezen.example/noyear": {
			"trackerName": "selezen", "name": "Matrix", "originalname": "Matrix",
			"types": []string{"movie"}, "relased": 0, "quality": 1080,
		},
		// Not eligible: tracker is disabled by config.
		"https://blocked.example/3": {
			"trackerName": "blocked", "name": "Matrix", "originalname": "Matrix",
			"types": []string{"movie"}, "relased": 1999, "quality": 480,
		},
	}
	src.add(key, storage.TorrentInfo{UpdateTime: time.Date(2026, 1, 4, 0, 0, 0, 0, time.UTC)}, bucket)
	cfg.DisableTrackers = []string{"blocked"}
	src.cfg = cfg

	got, err := QualitysWith(src, "Matrix", "Matrix", "", 1, 1000)
	if err != nil {
		t.Fatalf("QualitysWith: %v", err)
	}
	row, ok := got[key][1999]
	if !ok {
		t.Fatalf("missing key/year %s/1999 in %+v", key, got)
	}
	if !reflect.DeepEqual(row.Qualitys, []int{720, 1080}) {
		t.Errorf("qualitys = %v, want [720 1080]", row.Qualitys)
	}
	if !reflect.DeepEqual(row.Types, []string{"movie", "serial"}) {
		t.Errorf("types = %v, want [movie serial]", row.Types)
	}
	if !reflect.DeepEqual(row.Languages, []string{"eng", "rus"}) {
		t.Errorf("languages = %v, want [eng rus]", row.Languages)
	}
	wantCreate := time.Date(2019, 1, 1, 0, 0, 0, 0, time.UTC)
	if !row.CreateTime.Equal(wantCreate) {
		t.Errorf("createTime = %v, want earliest %v", row.CreateTime, wantCreate)
	}
	wantUpdate := time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)
	if !row.UpdateTime.Equal(wantUpdate) {
		t.Errorf("updateTime = %v, want latest %v", row.UpdateTime, wantUpdate)
	}
	if len(got) != 1 {
		t.Errorf("groups = %d, want 1", len(got))
	}
}

func TestQualitysWithFiltersByTypeAndPaginatesByFreshness(t *testing.T) {
	cfg := app.DefaultConfig()
	src := newFakeSource(cfg)
	matrix := map[string]storage.TorrentDetails{
		"u1": {"trackerName": "selezen", "name": "Matrix", "originalname": "Matrix", "types": []string{"movie"}, "relased": 1999, "quality": 1080, "updateTime": "2026-01-03T00:00:00Z"},
	}
	matrixReloaded := map[string]storage.TorrentDetails{
		"u2": {"trackerName": "selezen", "name": "Matrix Reloaded", "originalname": "Matrix Reloaded", "types": []string{"serial"}, "relased": 2021, "quality": 2160, "updateTime": "2026-01-02T00:00:00Z"},
	}
	src.add("matrix:matrix", storage.TorrentInfo{UpdateTime: time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)}, matrix)
	src.add("matrixreloaded:matrixreloaded", storage.TorrentInfo{UpdateTime: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)}, matrixReloaded)

	// Type filter: only serial rows count, so Matrix (movie) disappears.
	got, err := QualitysWith(src, "Matrix", "", "serial", 1, 1000)
	if err != nil {
		t.Fatalf("QualitysWith(type=serial): %v", err)
	}
	if _, ok := got["matrix:matrix"]; ok {
		t.Errorf("movie row survived type=serial filter: %+v", got)
	}
	if _, ok := got["matrixreloaded:matrixreloaded"][2021]; !ok {
		t.Errorf("Matrix Reloaded serial missing: %+v", got)
	}

	// Pagination: groups sorted by latest updateTime desc; page 1 = Matrix, page 2 = Dune.
	page1, err := QualitysWith(src, "Matrix", "", "", 1, 1)
	if err != nil {
		t.Fatalf("QualitysWith(page1): %v", err)
	}
	if len(page1) != 1 || len(page1["matrix:matrix"]) == 0 {
		t.Errorf("page1 = %+v, want only matrix:matrix", page1)
	}
	page2, err := QualitysWith(src, "Matrix", "", "", 2, 1)
	if err != nil {
		t.Fatalf("QualitysWith(page2): %v", err)
	}
	if len(page2) != 1 || len(page2["matrixreloaded:matrixreloaded"]) == 0 {
		t.Errorf("page2 = %+v, want only matrixreloaded:matrixreloaded", page2)
	}

	// take=-1 means no pagination at all.
	all, err := QualitysWith(src, "Matrix", "", "", 0, -1)
	if err != nil {
		t.Fatalf("QualitysWith(all): %v", err)
	}
	if len(all) != 2 {
		t.Errorf("take=-1 groups = %d, want 2", len(all))
	}

	// Empty name and originalname is an empty table, not an error.
	empty, err := QualitysWith(src, "", "", "", 1, 10)
	if err != nil || len(empty) != 0 {
		t.Errorf("empty query = (%+v, %v), want empty map", empty, err)
	}
}

func TestMergeDuplicateMagnetsFoldsTrackersAndKeepsHighestSeeders(t *testing.T) {
	items := []storage.TorrentDetails{
		{
			"trackerName": "kinozal",
			"title":       "Matrix",
			"name":        "Matrix",
			"magnet":      "magnet:?xt=urn:btih:ABCDEF0123456789ABCDEF0123456789ABCDEF01&dn=Matrix&tr=http%3A%2F%2Ftracker1.example",
			"sid":         3, "pir": 1,
			"createTime": "2026-01-01T00:00:00Z",
			"voices":     []string{"Дубляж"},
			"languages":  []string{"rus"},
		},
		{
			"trackerName": "megapeer",
			"title":       "Matrix",
			"name":        "Matrix",
			"magnet":      "magnet:?xt=urn:btih:abcdef0123456789abcdef0123456789abcdef01&tr=http%3A%2F%2Ftracker2.example",
			"sid":         10, "pir": 4,
			"createTime": "2026-01-02T00:00:00Z",
			"voices":     []string{"Гаврилов"},
			"languages":  []string{"eng"},
		},
		{
			"trackerName": "no-magnet",
			"name":        "Ignores",
			"magnet":      "not a magnet",
		},
	}

	got := MergeDuplicateMagnets(items)
	if len(got) != 1 {
		t.Fatalf("len = %d, want 1 folded item (no-magnet rows skipped): %+v", len(got), got)
	}
	item := got[0]
	if item["trackerName"] != "kinozal, megapeer" {
		t.Errorf("trackerName = %v, want kinozal, megapeer", item["trackerName"])
	}
	if asInt(item["sid"]) != 10 || asInt(item["pir"]) != 4 {
		t.Errorf("sid/pir = %v/%v, want 10/4", item["sid"], item["pir"])
	}
	if item["createTime"] != "2026-01-02T00:00:00Z" {
		t.Errorf("createTime = %v, want newer", item["createTime"])
	}
	magnet := asString(item["magnet"])
	for _, want := range []string{
		"xt=urn:btih:abcdef0123456789abcdef0123456789abcdef01",
		"tracker1.example",
		"tracker2.example",
	} {
		if !containsSubstr(magnet, want) {
			t.Errorf("magnet %q missing %q", magnet, want)
		}
	}
	if voices := asStringSlice(item["voices"]); !reflect.DeepEqual(voices, []string{"Дубляж", "Гаврилов"}) {
		t.Errorf("voices = %v, want both merged", voices)
	}
	if langs := asStringSlice(item["languages"]); !reflect.DeepEqual(langs, []string{"rus", "eng"}) {
		t.Errorf("languages = %v, want both merged", langs)
	}
	if title := asString(item["title"]); title != "Matrix | Дубляж | Гаврилов" {
		t.Errorf("title = %q, want kinozal title with merged voices", title)
	}
}

func containsSubstr(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func TestFilterTorrentResultsFiltersAndSorts(t *testing.T) {
	items := []storage.TorrentDetails{
		{
			"trackerName": "selezen", "relased": 1999, "quality": 1080,
			"videotype": "hdr", "voices": []string{"Дубляж"}, "seasons": []int{1, 2},
			"sid": 5, "pir": 10, "size": 300,
			"createTime": "2026-01-01T00:00:00Z", "updateTime": "2026-01-02T00:00:00Z",
		},
		{
			"trackerName": "kinozal", "relased": 2021, "quality": 720,
			"videotype": "sdr", "voices": []string{"Гаврилов"}, "seasons": []int{3},
			"sid": 20, "pir": 1, "size": 100,
			"createTime": "2026-01-03T00:00:00Z", "updateTime": "2026-01-01T00:00:00Z",
		},
		{
			"trackerName": "selezen", "relased": 1999, "quality": 720,
			"videotype": "sdr", "voices": []string{"Дубляж"}, "seasons": []any{float64(2)},
			"sid": 1, "pir": 2, "size": 500,
			"createTime": "2026-01-05T00:00:00Z", "updateTime": "2026-01-05T00:00:00Z",
		},
	}

	cases := []struct {
		name  string
		p     storage.TorrentsParams
		wantN int
	}{
		{"all", storage.TorrentsParams{}, 3},
		{"tracker", storage.TorrentsParams{Tracker: "selezen"}, 2},
		{"relased", storage.TorrentsParams{Relased: 2021}, 1},
		{"quality", storage.TorrentsParams{Quality: 1080}, 1},
		{"videotype", storage.TorrentsParams{VideoType: "sdr"}, 2},
		{"voice", storage.TorrentsParams{Voice: "Дубляж"}, 2},
		{"season", storage.TorrentsParams{Season: 2}, 2},
		{"combined", storage.TorrentsParams{Tracker: "selezen", Quality: 720, Season: 2}, 1},
	}
	for _, c := range cases {
		if got := filterTorrentResults(items, c.p); len(got) != c.wantN {
			t.Errorf("%s: len = %d, want %d", c.name, len(got), c.wantN)
		}
	}

	bySid := filterTorrentResults(items, storage.TorrentsParams{Sort: "sid"})
	if asInt(bySid[0]["sid"]) != 20 || asInt(bySid[1]["sid"]) != 5 || asInt(bySid[2]["sid"]) != 1 {
		t.Errorf("sort=sid order = %v/%v/%v, want 20/5/1", bySid[0]["sid"], bySid[1]["sid"], bySid[2]["sid"])
	}
	bySize := filterTorrentResults(items, storage.TorrentsParams{Sort: "size"})
	if asFloat(bySize[0]["size"]) != 500 || asFloat(bySize[2]["size"]) != 100 {
		t.Errorf("sort=size order = %v/%v/%v, want 500/300/100", bySize[0]["size"], bySize[1]["size"], bySize[2]["size"])
	}
	byUpdate := filterTorrentResults(items, storage.TorrentsParams{Sort: "update"})
	if asString(byUpdate[0]["trackerName"]) != "selezen" || byUpdate[0]["updateTime"] != "2026-01-05T00:00:00Z" {
		t.Errorf("sort=update first = %+v, want newest selezen", byUpdate[0])
	}
}

func TestSearchWithQueryKeepsNewestURLAndSkipsKPK(t *testing.T) {
	cfg := app.DefaultConfig()
	src := newFakeSource(cfg)
	key := "matrix:matrix"
	old := storage.TorrentDetails{
		"trackerName": "selezen", "title": "Matrix (1999) 720p", "name": "Matrix", "originalname": "Matrix",
		"_sn": "matrix", "_so": "matrix", "types": []string{"movie"}, "relased": 1999,
		"url": "https://selezen.example/1", "createTime": "2026-01-01T00:00:00Z", "updateTime": "2026-01-01T00:00:00Z",
	}
	newer := storage.TorrentDetails{
		"trackerName": "kinozal", "title": "Matrix (1999) 1080p", "name": "Matrix", "originalname": "Matrix",
		"_sn": "matrix", "_so": "matrix", "types": []string{"movie"}, "relased": 1999,
		"url": "https://selezen.example/1", "createTime": "2026-01-02T00:00:00Z", "updateTime": "2026-01-02T00:00:00Z",
	}
	kpk := storage.TorrentDetails{
		"trackerName": "selezen", "title": "Matrix КПК", "name": "Matrix", "originalname": "Matrix",
		"_sn": "matrix", "_so": "matrix", "types": []string{"movie"}, "relased": 1999,
		"url": "https://selezen.example/kpk", "createTime": "2026-01-03T00:00:00Z", "updateTime": "2026-01-03T00:00:00Z",
	}
	src.add(key, storage.TorrentInfo{UpdateTime: time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)}, map[string]storage.TorrentDetails{
		"old": old, "new": newer, "kpk": kpk,
	})

	got, err := SearchWith(src, "Matrix", "", "", 0, 0)
	if err != nil {
		t.Fatalf("SearchWith: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("results = %d, want 1 per URL: %+v", len(got), got)
	}
	if got[0]["trackerName"] != "kinozal" {
		t.Errorf("tracker = %v, want newer kinozal record", got[0]["trackerName"])
	}
}

// MergeDuplicateMagnets must keep the input order (which is already sorted by
// freshness): iterating the folding map directly made Torznab feeds swap items
// randomly between requests.
func TestMergeDuplicateMagnetsPreservesInputOrder(t *testing.T) {
	items := make([]storage.TorrentDetails, 12)
	for i := range items {
		items[i] = storage.TorrentDetails{
			"trackerName": string(rune('a' + i)),
			"magnet":      "magnet:?xt=urn:btih:" + string(rune('a'+i)),
			"title":       "T",
		}
	}
	for iter := 0; iter < 20; iter++ {
		got := MergeDuplicateMagnets(items)
		if len(got) != len(items) {
			t.Fatalf("iter %d: len = %d, want %d", iter, len(got), len(items))
		}
		for i := range got {
			if got[i]["trackerName"] != items[i]["trackerName"] {
				t.Fatalf("iter %d: item %d tracker = %v, want %v", iter, i, got[i]["trackerName"], items[i]["trackerName"])
			}
		}
	}
}
