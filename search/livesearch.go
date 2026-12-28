package search

import (
	"sort"
	"strconv"
	"strings"

	"jacorange/core"
	"jacorange/storage"
)

// LiveSearchHint carries the card filters of a client request (Lampa's
// year and is_serial, or the native year/type pair) into an on-demand tracker
// lookup.
//
// A tracker's search page is sorted by upload date, so the first rows of a
// query like "Джентльмены" are this year's series while the film the client
// asked for (year=2019, is_serial=1) sits further down the same page. Without
// the hint the live search stored the newest rows and the card kept showing
// only the two rows that happened to be indexed earlier.
type LiveSearchHint struct {
	Year     int
	IsSerial int // 1 фильм, 2 сериал, 3 tvshow, 4 документальный, 5 аниме; иначе — любой
}

// Normalized drops values the search does not understand, so -1/0 and an
// out-of-range is_serial mean "no constraint" instead of hiding every row.
func (h LiveSearchHint) Normalized() LiveSearchHint {
	out := LiveSearchHint{Year: h.Year}
	if out.Year < 0 {
		out.Year = 0
	}
	if h.IsSerial >= 1 && h.IsSerial <= 5 {
		out.IsSerial = h.IsSerial
	}
	return out
}

// Empty reports whether the hint constrains nothing.
func (h LiveSearchHint) Empty() bool {
	n := h.Normalized()
	return n.Year == 0 && n.IsSerial == 0
}

// Key identifies the hint in the live-search cache/single-flight map: the same
// title requested as a 2019 film and as a 2026 series must not share one run.
func (h LiveSearchHint) Key() string {
	n := h.Normalized()
	if n.Year == 0 && n.IsSerial == 0 {
		return ""
	}
	parts := make([]string, 0, 2)
	if n.Year > 0 {
		parts = append(parts, "y"+strconv.Itoa(n.Year))
	}
	if n.IsSerial > 0 {
		parts = append(parts, "t"+strconv.Itoa(n.IsSerial))
	}
	return strings.Join(parts, "-")
}

// SelectLiveCandidates picks up to limit rows from one tracker search page for
// an on-demand lookup.
//
// Rows that do not answer the query at all are dropped: tracker search engines
// sometimes match a token loosely ("1+1" used to store unrelated fresh
// releases). When the client sent a card hint, rows matching the requested
// year/type are preferred; the exact title and seeders decide which of them fit
// into the per-tracker budget, so one popular film release is not crowded out
// by a dozen series of the same name. If nothing matches the hint (for example
// a tracker row has no parsed year), the relevant rows are kept as a fallback.
func SelectLiveCandidates(rows []storage.TorrentDetails, limit int, query string, hint LiveSearchHint) []storage.TorrentDetails {
	if limit <= 0 || len(rows) == 0 {
		return nil
	}
	hint = hint.Normalized()
	q := strings.TrimSpace(query)

	relevant := make([]storage.TorrentDetails, 0, len(rows))
	for _, row := range rows {
		if q != "" && !RowMatchesQuery(row, q) {
			continue
		}
		relevant = append(relevant, row)
	}
	if len(relevant) == 0 {
		return nil
	}

	candidates := relevant
	if !hint.Empty() {
		matched := make([]storage.TorrentDetails, 0, len(relevant))
		for _, row := range relevant {
			if matchJackettExact(row, hint.IsSerial, hint.Year) {
				matched = append(matched, row)
			}
		}
		if len(matched) > 0 {
			candidates = matched
		}
	}

	if hint.Empty() {
		if len(candidates) > limit {
			candidates = candidates[:limit]
		}
		return candidates
	}

	type rankedRow struct {
		row       storage.TorrentDetails
		yearRank  int
		exactRank int
		seeds     int
	}
	normQuery := core.SearchName(q)
	ranked := make([]rankedRow, len(candidates))
	for i, row := range candidates {
		yearRank := 0
		if hint.Year > 0 {
			released := asInt(row["relased"])
			if released != hint.Year {
				delta := released - hint.Year
				if delta < 0 {
					delta = -delta
				}
				if delta > 1000 {
					delta = 1000
				}
				yearRank = delta + 1
			}
		}
		exactRank := 1
		if normQuery != "" {
			for _, field := range []string{"name", "originalname"} {
				if core.SearchName(asString(row[field])) == normQuery {
					exactRank = 0
					break
				}
			}
		}
		ranked[i] = rankedRow{
			row:       row,
			yearRank:  yearRank,
			exactRank: exactRank,
			seeds:     asInt(row["sid"]),
		}
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].yearRank != ranked[j].yearRank {
			return ranked[i].yearRank < ranked[j].yearRank
		}
		if ranked[i].exactRank != ranked[j].exactRank {
			return ranked[i].exactRank < ranked[j].exactRank
		}
		if ranked[i].seeds != ranked[j].seeds {
			return ranked[i].seeds > ranked[j].seeds
		}
		return false
	})
	if len(ranked) > limit {
		ranked = ranked[:limit]
	}
	out := make([]storage.TorrentDetails, len(ranked))
	for i := range ranked {
		out[i] = ranked[i].row
	}
	return out
}
