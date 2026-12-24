package nnmclub

import (
	"os"
	"strings"
	"testing"
	"time"
)

// A real tracker.php?nm= results page. Its rows share nothing with the portal
// listing the sweep walks: the forum comes from tracker.php?f=, the topic link
// carries the title in <b>, and the magnet is not on the page at all — it is
// built later from the .torrent download.
func TestParseSearchHTMLFromRealPage(t *testing.T) {
	b, err := os.ReadFile("testdata/search_page.html")
	if err != nil {
		t.Skipf("no fixture: %v", err)
	}
	items := parseSearchHTML("https://nnmclub.to", string(b), time.Now().UTC())
	if len(items) == 0 {
		t.Fatal("no rows parsed from a real search page")
	}
	for _, it := range items {
		types, _ := it["types"].([]string)
		if len(types) == 0 {
			t.Errorf("row without types: %v", it["title"])
		}
		if strings.TrimSpace(asString(it["name"])) == "" {
			t.Errorf("row without name: %v", it["title"])
		}
		if strings.TrimSpace(asString(it["url"])) == "" {
			t.Errorf("row without url: %v", it["title"])
		}
		if strings.TrimSpace(asString(it["sizeName"])) == "" {
			t.Errorf("row without size: %v", it["title"])
		}
		if strings.TrimSpace(asString(it["_dl"])) == "" {
			t.Errorf("row without a .torrent id: %v", it["title"])
		}
	}
}

func TestNNMClubSearchCat(t *testing.T) {
	cases := []struct {
		forum, title string
		want         string
	}{
		{"Онгоинги", "Koori no Jouheki [2026, TV, 27 эп.] WebRip 1080p raw", "1"},
		{"Отечественные Мультфильмы 20-го века (HD, FHD, UHD)", "Стрекоза и муравей (1961) HDTVRip", "7"},
		{"Зарубежные сериалы", "Пацаны / The Boys (2019) WEB-DL", "4"},
		{"Новинки кино", "Дюна / Dune (2021) BDRip 1080p", "6"},
		{"", "Пацаны [S03] (2022) WEB-DL 1080p", "4"},
	}
	for _, c := range cases {
		if got := nnmclubSearchCat(c.forum, c.title); got != c.want {
			t.Errorf("nnmclubSearchCat(%q, %q) = %s, want %s", c.forum, c.title, got, c.want)
		}
	}
}
