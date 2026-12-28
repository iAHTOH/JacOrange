package search

import (
	"testing"

	"jacorange/storage"
)

func liveRow(name, original string, year int, types []string, seeds int, url string) storage.TorrentDetails {
	return storage.TorrentDetails{
		"title":        name + " / " + original,
		"name":         name,
		"originalname": original,
		"relased":      year,
		"types":        types,
		"sid":          seeds,
		"url":          url,
	}
}

// A tracker search page is sorted by upload date: without the card hint the
// live search kept the newest series and never reached the film the client
// asked for.
func TestSelectLiveCandidatesPrefersYearAndType(t *testing.T) {
	rows := []storage.TorrentDetails{
		liveRow("Джентльмены", "The Gentlemen", 2026, []string{"serial"}, 900, "serial-2026"),
		liveRow("Джентльмены", "The Gentlemen", 2024, []string{"serial"}, 800, "serial-2024"),
		liveRow("Джентльмены удачи", "Gentlemen of Fortune", 1971, []string{"movie"}, 700, "movie-1971"),
		liveRow("Джентльмены", "The Gentlemen", 2019, []string{"movie"}, 100, "movie-1080"),
		liveRow("Джентльмены", "The Gentlemen", 2019, []string{"movie"}, 300, "movie-2160"),
		liveRow("Джентльмены", "The Gentlemen", 2019, []string{"movie"}, 200, "movie-720"),
	}
	got := SelectLiveCandidates(rows, 2, "Джентльмены", LiveSearchHint{Year: 2019, IsSerial: 1})
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2", len(got))
	}
	if got[0]["url"] != "movie-2160" || got[1]["url"] != "movie-720" {
		t.Fatalf("selected %v, %v; want the 2019 film rows ordered by seeders", got[0]["url"], got[1]["url"])
	}
}

// Without a year Lampa's quality table still asks for type=movie: an exact
// title match must win over a longer film whose name merely contains the word.
func TestSelectLiveCandidatesExactTitleBeforeSeeds(t *testing.T) {
	rows := []storage.TorrentDetails{
		liveRow("Джентльмены удачи", "Gentlemen of Fortune", 1971, []string{"movie"}, 900, "other"),
		liveRow("Джентльмены", "The Gentlemen", 2019, []string{"movie"}, 100, "exact"),
		liveRow("Джентльмены", "The Gentlemen", 2026, []string{"serial"}, 800, "serial"),
	}
	got := SelectLiveCandidates(rows, 1, "Джентльмены", LiveSearchHint{IsSerial: 1})
	if len(got) != 1 || got[0]["url"] != "exact" {
		t.Fatalf("selected %v, want the exact-title film", got)
	}
}

// A noisy tracker search page used to store unrelated fresh releases. The live
// search now keeps only rows whose names contain the query words.
func TestSelectLiveCandidatesDropsIrrelevantRows(t *testing.T) {
	rows := []storage.TorrentDetails{
		liveRow("Мастодонт", "Mastodon", 2026, []string{"serial"}, 100, "noise"),
		liveRow("Джентльмены", "The Gentlemen", 2019, []string{"movie"}, 50, "target"),
	}
	got := SelectLiveCandidates(rows, 4, "Джентльмены", LiveSearchHint{Year: 2019, IsSerial: 1})
	if len(got) != 1 || got[0]["url"] != "target" {
		t.Fatalf("selected %+v, want only the relevant row", got)
	}
	if got := SelectLiveCandidates(rows, 4, "Совсем другое", LiveSearchHint{}); len(got) != 0 {
		t.Fatalf("irrelevant rows were kept: %+v", got)
	}
}

// If the hint matches nothing on the page (a tracker row may have no parsed
// year), relevant rows are still stored instead of losing the whole search.
func TestSelectLiveCandidatesFallsBackWhenHintMisses(t *testing.T) {
	rows := []storage.TorrentDetails{
		liveRow("Джентльмены", "The Gentlemen", 0, []string{"movie"}, 100, "unknown-year"),
	}
	got := SelectLiveCandidates(rows, 4, "Джентльмены", LiveSearchHint{Year: 2019, IsSerial: 1})
	if len(got) != 1 || got[0]["url"] != "unknown-year" {
		t.Fatalf("selected %+v, want the relevant fallback row", got)
	}
}

func TestLiveSearchHintKey(t *testing.T) {
	if got := (LiveSearchHint{}).Key(); got != "" {
		t.Errorf("empty hint key = %q", got)
	}
	if got := (LiveSearchHint{IsSerial: -1}).Key(); got != "" {
		t.Errorf("is_serial=-1 must be unconstrained, got %q", got)
	}
	if got := (LiveSearchHint{Year: 2019, IsSerial: 1}).Key(); got != "y2019-t1" {
		t.Errorf("hint key = %q, want y2019-t1", got)
	}
	if (LiveSearchHint{Year: 2019, IsSerial: 1}).Key() == (LiveSearchHint{Year: 2026, IsSerial: 2}).Key() {
		t.Error("different card hints share a key")
	}
}
