package rutracker

import (
	"os"
	"strings"
	"testing"
)

// The search results page (tracker.php?nm=) shares no markup with the forum
// listing the sweep walks — different row class, no torTopic link, the forum
// named in the row itself and a unix timestamp for the added date. This
// fixture is a real search page: if the extractors drift, an on-demand search
// silently answers with nothing.
func TestParseSearchRowsFromRealPage(t *testing.T) {
	b, err := os.ReadFile("testdata/search_page.html")
	if err != nil {
		t.Skipf("no fixture: %v", err)
	}
	items := parseSearchRows(string(b), "https://rutracker.org")
	if len(items) == 0 {
		t.Fatal("no rows parsed from a real search page")
	}
	for _, it := range items {
		types, _ := it["types"].([]string)
		if len(types) == 0 {
			t.Errorf("row without types: %v", it["title"])
		}
		if strings.TrimSpace(asString(it["url"])) == "" {
			t.Errorf("row without url: %v", it["title"])
		}
		if !strings.Contains(asString(it["url"]), "viewtopic.php?t=") {
			t.Errorf("url is not a topic link: %v", it["url"])
		}
		if strings.TrimSpace(asString(it["name"])) == "" {
			t.Errorf("row without name: %v", it["title"])
		}
		if strings.TrimSpace(asString(it["sizeName"])) == "" {
			t.Errorf("row without size: %v", it["title"])
		}
		if strings.Contains(asString(it["sizeName"]), "&nbsp;") || strings.Contains(asString(it["sizeName"]), "↓") {
			t.Errorf("size kept its markup: %q", it["sizeName"])
		}
		if asString(it["createTime"]) == "" {
			t.Errorf("row without createTime: %v", it["title"])
		}
	}
}

// A search row names its forum, which is a category id — the type list and the
// title rules are keyed on it, so the row must be typed from the forum and not
// from a guess.
func TestQuickSearchCatUsesTheForumFromTheRow(t *testing.T) {
	if got := quickSearchCat("1950", "Микки 17 / Mickey 17 (Пон Джун-хо) [2025, США, WEB-DLRip]"); got != "1950" {
		t.Errorf("quickSearchCat = %s, want the row's own forum 1950", got)
	}
	if got := quickSearchCat("", "Пацаны [S03] (2022) WEB-DL"); got != liveSearchSerialCat {
		t.Errorf("a season marker should fall back to the serial category, got %s", got)
	}
	if got := quickSearchCat("", "Дюна / Dune (2021) BDRip"); got != liveSearchMovieCat {
		t.Errorf("a plain title should fall back to the movie category, got %s", got)
	}
}
