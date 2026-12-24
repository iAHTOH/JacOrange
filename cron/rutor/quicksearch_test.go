package rutor

import (
	"os"
	"strings"
	"testing"
)

// The on-demand search reuses the browse-page row parser with a guessed
// category, because rutor's search results carry no category column. This
// fixture is a real /search page: if the guess or the parser drifts, a Lampa
// search answered from here would come back without types.
func TestQuickSearchRowsFromRealPage(t *testing.T) {
	b, err := os.ReadFile("testdata/search_page.html")
	if err != nil {
		t.Skipf("no fixture: %v", err)
	}
	items := parseRowsHTML("https://rutor.is", guessCategory, string(b))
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
		if strings.TrimSpace(asString(it["magnet"])) == "" {
			t.Errorf("row without magnet: %v", it["title"])
		}
		if strings.TrimSpace(asString(it["url"])) == "" {
			t.Errorf("row without url: %v", it["title"])
		}
	}
}

// A title with a season marker is what tells a serial from a movie when the
// category is unknown — the type list Lampa filters on depends on it.
func TestGuessCategory(t *testing.T) {
	cases := []struct {
		title string
		want  string
	}{
		{"Дюна: Пророчество / Dune: Prophecy [S01] (2024) UHD WEB-DL 2160p", "4"},
		{"Пацаны / The Boys (Сезон 3) [2022, WEB-DL]", "4"},
		{"Дюна / Dune (2021) BDRip 1080p", "1"},
		{"Планета Дюна / Planet Dune (2021) WEB-DL 1080p | P", "1"},
	}
	for _, c := range cases {
		if got := guessCategory(c.title); got != c.want {
			t.Errorf("guessCategory(%q) = %s, want %s", c.title, got, c.want)
		}
	}
}
