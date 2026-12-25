package p2p

import (
	"path"
	"regexp"
	"strings"
	"unicode"

	"jacorange/core"
	"jacorange/storage"
)

// fileKind is what a torrent's file list says it is: the spider refuses
// anything that carries neither video nor audio, which is what keeps the index
// free of game repacks, program installers and e-book dumps.
type fileKind int

const (
	kindNone fileKind = iota
	kindVideo
	kindAudio
)

var (
	videoExts = map[string]bool{
		".mkv": true, ".mp4": true, ".avi": true, ".ts": true, ".m2ts": true,
	}
	audioExts = map[string]bool{
		".mp3": true, ".m4b": true, ".flac": true,
	}
	yearRe = regexp.MustCompile(`(?:^|[\s(\[-])((?:19|20)\d{2})(?:[\s)\]-]|$)`)
	// seasonRe spots an episode/season marker in a name, which is the only
	// signal a DHT-delivered name has for "serial" rather than "movie".
	seasonRe = regexp.MustCompile(`(?i)(?:^|[\s._-])(?:s\d{1,2}(?:e\d{1,2})?|сезон|серия|выпуск|e\d{1,3}\b)`)
	animeRe  = regexp.MustCompile(`(?i)(?:аниме|anime|аниме-сериал)`)
)

// classifyFiles reports whether the info dictionary describes video, audio or
// nothing the spider wants. A Blu-ray structure has no file extension at all —
// the .bdmv sits in a directory name — so the path is checked too.
func classifyFiles(info core.TorrentInfo) fileKind {
	names := make([]string, 0, len(info.Files)+1)
	if len(info.Files) == 0 {
		names = append(names, info.Name)
	} else {
		for _, f := range info.Files {
			names = append(names, f.Path)
		}
	}
	kind := kindNone
	for _, n := range names {
		lower := strings.ToLower(n)
		ext := path.Ext(lower)
		switch {
		case videoExts[ext] || strings.Contains(lower, "bdmv") || strings.HasSuffix(lower, ".m2ts."):
			return kindVideo
		case audioExts[ext]:
			kind = kindAudio
		}
	}
	return kind
}

// hasCyrillic reports whether s carries any Cyrillic letter. It is the cheapest
// signal that a DHT-delivered torrent belongs to the Russian-language segment
// the index serves.
func hasCyrillic(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Cyrillic, r) {
			return true
		}
	}
	return false
}

// cleanTorrentName turns a raw torrent name into something presentable:
// dots and underscores become spaces and the debris around them is collapsed.
func cleanTorrentName(raw string) string {
	s := strings.TrimSpace(raw)
	repl := strings.NewReplacer(".", " ", "_", " ", "  ", " ")
	s = repl.Replace(s)
	if fields := strings.Fields(s); len(fields) > 0 {
		s = strings.Join(fields, " ")
	}
	return strings.Trim(s, " -–—[]()")
}

// spiderName splits a raw torrent name into a display title, a Russian name, an
// original name and a release year.
//
// A DHT-delivered name is the only input available — there is no tracker page
// with a parsed pair of titles — so the split is heuristic: everything before
// the year is the name, and when that part mixes scripts the Cyrillic words
// become the Russian name while the Latin ones stay as the original.
func spiderName(raw string) (title, name, original string, year int) {
	title = cleanTorrentName(raw)
	if title == "" {
		return "", "", "", 0
	}
	prefix := title
	if m := yearRe.FindStringSubmatchIndex(title); m != nil {
		cand := title[m[2]:m[3]]
		if n := atoi4(cand); n >= 1900 {
			year = n
			prefix = strings.TrimSpace(strings.Trim(title[:m[0]], " -–—[(."))
		}
	}
	if prefix == "" {
		prefix = title
	}
	prefix = strings.Trim(prefix, " -–—[(.")
	var cyr, lat []string
	for _, w := range strings.Fields(prefix) {
		switch {
		case hasCyrillic(w):
			cyr = append(cyr, w)
		case hasLatin(w):
			lat = append(lat, w)
		}
	}
	switch {
	case len(cyr) > 0 && len(lat) > 0:
		name = strings.Join(cyr, " ")
		original = strings.Join(lat, " ")
	case len(cyr) > 0:
		name = strings.Join(cyr, " ")
	default:
		name = strings.Join(lat, " ")
		original = name
	}
	if name == "" {
		name = prefix
	}
	return title, name, original, year
}

func hasLatin(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Latin, r) {
			return true
		}
	}
	return false
}

func atoi4(s string) int {
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0
		}
		n = n*10 + int(r-'0')
	}
	return n
}

// spiderTypes maps the file kinds and the name markers onto the types the
// search API filters on. The vocabulary is the one the trackers use (see
// storage.isSerialType), so a spider record is indistinguishable from a parsed
// one for Lampa.
func spiderTypes(kind fileKind, title string) []string {
	if kind == kindAudio {
		if strings.Contains(strings.ToLower(title), "аудиокниг") {
			return []string{"audiobook"}
		}
		return []string{"music"}
	}
	switch {
	case animeRe.MatchString(title):
		return []string{"anime"}
	case seasonRe.MatchString(title):
		return []string{"serial"}
	default:
		return []string{"movie"}
	}
}

// normalizeSpiderName fills the record's name fields, its quality/voices
// metadata and its type list from the raw torrent name.
//
// The quality, videotype, voices and seasons are computed by the same
// storage.UpdateFullDetails the tracker parsers feed, so the studio dictionary
// and the quality rules are shared rather than duplicated.
func normalizeSpiderName(rec *Record, rawName string, kind fileKind) {
	title, name, original, year := spiderName(rawName)
	rec.Title = title
	rec.Name = name
	rec.OriginalName = original
	rec.SearchName = core.SearchName(name)
	rec.SearchOrigName = core.SearchName(original)
	if rec.SearchOrigName == "" {
		rec.SearchOrigName = rec.SearchName
	}
	rec.ReleaseYear = year
	rec.Types = spiderTypes(kind, title)

	td := storage.TorrentDetails{"title": title}
	storage.UpdateFullDetails(td)
	if q, ok := td["quality"].(int); ok {
		rec.Quality = q
	}
	if vt, ok := td["videotype"].(string); ok {
		rec.VideoType = vt
	}
	if voices, ok := td["voices"].([]string); ok {
		rec.Voices = voices
	}
	if langs, ok := td["languages"].([]string); ok {
		rec.Languages = langs
	}
	if seasons, ok := td["seasons"].([]int); ok {
		rec.Seasons = seasons
	}
}

// relevantTorrent is the anti-spam gate: a DHT-delivered torrent is taken only
// if its name is in the language the index serves (Cyrillic) or names a studio
// from the voice dictionary. Everything else is somebody else's segment of the
// swarm and would only dilute search results.
func relevantTorrent(rec Record) bool {
	return hasCyrillic(rec.Title) || len(rec.Voices) > 0
}
