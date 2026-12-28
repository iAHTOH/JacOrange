package search

import (
	"testing"

	"jacorange/storage"
)

// row is a torrent row as the index hands it back after a search.
func row(title, name, original string, relased int) storage.TorrentDetails {
	return storage.TorrentDetails{"title": title, "name": name, "originalname": original, "relased": relased}
}

// The case from the field: a request for "180" was answered in 48ms by the
// substring search — Veeam 13.0.1.180, WWE SmackDown #180, VA vol.180 — and the
// trackers were never asked. None of those rows is an answer.
func TestRowsRelevantNumericQueryIgnoresVersionNumbers(t *testing.T) {
	rows := []storage.TorrentDetails{
		row("Veeam Backup 13.0.1.180", "Veeam Backup", "Veeam Backup", 0),
		row("WWE SmackDown #180", "WWE SmackDown", "WWE SmackDown", 0),
		row("VA - vol.180", "VA vol 180", "VA vol 180", 0),
	}
	if RowsRelevant(rows, 2011, "180") {
		t.Error("a version number was taken for the title 180")
	}
	// Even without a year: "13.0.1.180" is one word, "180" does not match it.
	if RowsRelevant(rows[:1], 0, "180") {
		t.Error("13.0.1.180 answered a search for 180")
	}
}

// A number as a whole word is still not enough: "One Friday Fights 180" is an
// episode with a number in it. The number has to open the name.
func TestRowsRelevantNumberedEpisodesAreNotTheTitle(t *testing.T) {
	rows := []storage.TorrentDetails{
		row("One Friday Fights 180", "One Friday Fights 180", "One Friday Fights 180", 0),
		row("WWE SmackDown #180", "WWE SmackDown #180", "WWE SmackDown #180", 0),
		row("VA - vol.180", "VA vol 180", "VA vol 180", 0),
		row("Xrecode 1.180", "Xrecode 1.180", "Xrecode 1.180", 0),
	}
	if RowsRelevant(rows, 0, "180") {
		t.Error("a numbered episode answered a search for the film 180")
	}
	// A title that does open with the number is an answer.
	if !RowsRelevant([]storage.TorrentDetails{row("180 градусов (2011)", "180 градусов", "180 Degrees", 2011)}, 0, "180") {
		t.Error("«180 градусов» was not recognised as an answer for 180")
	}
}

func TestRowsRelevantNumericQueryNeedsTheYear(t *testing.T) {
	// The row really is the film 180 (2011).
	rows := []storage.TorrentDetails{row("180 (2011) BDRip 1080p", "180", "180", 2011)}
	if !RowsRelevant(rows, 2011, "180") {
		t.Error("the film 180 (2011) was not recognised as an answer")
	}
	if !RowsRelevant(rows, 2012, "180") {
		t.Error("a neighbouring year (±1) must still count as the same title")
	}
	if RowsRelevant(rows, 2018, "180") {
		t.Error("a row from another year answered a search for 2011")
	}
}

// Fresh rows from a tracker come with relased=0. A request that named a year
// cannot be settled by them — the strict re-read drops them anyway, and the
// handler has a read without the year for exactly that case.
func TestRowsRelevantYearRejectsRowsWithoutOne(t *testing.T) {
	rows := []storage.TorrentDetails{row("Джозефина (2026) WEB-DL", "Джозефина", "Josephine", 0)}
	if RowsRelevant(rows, 2026, "Джозефина") {
		t.Error("a row with relased=0 answered a search for 2026")
	}
	if !RowsRelevant(rows, 0, "Джозефина") {
		t.Error("without a year the same row is a fine answer")
	}
}

// The "Джозефина" case: Lampa sends Query=Josephine&title=Джозефина&year=2026,
// and the index answers with Josephine Odhil and Tape Five — Latin name in the
// row, no year, not the serial that was asked for.
func TestRowsRelevantBilingualQueryAndYear(t *testing.T) {
	rows := []storage.TorrentDetails{
		row("Josephine Odhil - Discography", "Josephine Odhil", "Josephine Odhil", 0),
		row("Tape Five - Tonight Josephine!", "Tape Five", "Tape Five", 2019),
	}
	if RowsRelevant(rows, 2026, "Джозефина", "Josephine") {
		t.Error("garbage rows settled a search for Джозефина (2026)")
	}
	if !RowsRelevant(rows, 2019, "Josephine") {
		t.Error("the 2019 album is an answer when no other name was given")
	}
}

func TestRowsRelevantWholeWordMatters(t *testing.T) {
	// "Оно" must not be answered by "Онода" or "Оноре".
	rows := []storage.TorrentDetails{row("Оноре де Бальзак", "Оноре де Бальзак", "", 0)}
	if RowsRelevant(rows, 0, "Оно") {
		t.Error("a prefix of another word answered a whole-word search")
	}
	rows = []storage.TorrentDetails{row("Оно (2017) WEB-DL", "Оно", "It", 2017)}
	if !RowsRelevant(rows, 0, "Оно") {
		t.Error("Оно (2017) was not recognised")
	}
}

// "Дюна 3" is a request whose second word is a number the title does not carry:
// the first word decides, one-letter tokens are not compared at all.
func TestRowsRelevantMultiWordQuery(t *testing.T) {
	rows := []storage.TorrentDetails{row("Дюна: Часть вторая (2024)", "Дюна: Часть вторая", "Dune: Part Two", 2024)}
	if !RowsRelevant(rows, 0, "Дюна 3") {
		t.Error("a Дюна row did not answer «Дюна 3»")
	}
	if RowsRelevant(rows, 0, "Пацаны 3") {
		t.Error("a Дюна row answered «Пацаны 3»")
	}
}

// Queries with nothing to compare are not judged: forcing a live lookup for a
// one-letter title would be noise.
func TestRowsRelevantOneCharQueryIsNotJudged(t *testing.T) {
	rows := []storage.TorrentDetails{row("Я иду искать", "Я иду искать", "", 0)}
	if !RowsRelevant(rows, 0, "Я") {
		t.Error("a one-letter query must not send the search to the trackers")
	}
	if !RowsRelevant(nil, 0, "") {
		t.Error("an empty query must not send the search to the trackers")
	}
}

// A row can match through its original name, not only through the Russian one.
func TestRowsRelevantMatchesOriginalName(t *testing.T) {
	rows := []storage.TorrentDetails{row("Дюна: Часть вторая (2024)", "Дюна", "Dune Part Two", 2024)}
	if !RowsRelevant(rows, 0, "Dune") {
		t.Error("the original name was not compared")
	}
}

func TestRowMatchesQueryFiltersNoisySearchResults(t *testing.T) {
	greenMile := row("Зеленая миля / The Green Mile (1999) BDRip 1080p", "Зеленая миля", "The Green Mile", 1999)
	coyote := row("Хитрый койот / Coyote vs. Acme (Дэйв Грин / Dave Green) [2026]", "Хитрый койот", "Coyote vs. Acme", 2026)
	oneMile := row("Одна миля: Глава первая / One Mile: Chapter One (2026)", "Одна миля: Глава первая", "One Mile: Chapter One", 2026)
	greenGold := row("Зелень и золото / Green and Gold (2025)", "Зелень и золото", "Green and Gold", 2025)

	if !RowMatchesQuery(greenMile, "The Green Mile") {
		t.Error("the real The Green Mile row was rejected")
	}
	if !RowMatchesQuery(greenMile, "Зелёная миля") {
		t.Error("ё/е normalization failed for the Russian query")
	}
	for _, candidate := range []storage.TorrentDetails{coyote, oneMile, greenGold} {
		if RowMatchesQuery(candidate, "The Green Mile") {
			t.Errorf("irrelevant row %q matched The Green Mile", candidate["title"])
		}
	}
}
