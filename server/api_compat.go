package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"jacorange/app"
	"jacorange/storage"
)

// availableTrackers returns the enabled tracker slugs advertised by the API
// (GET /api/v1.0/trackers, GET /api/v2.0/indexers, Torznab t=indexers).
// `synctrackers` narrows the catalogue when set; `disable_trackers` always
// wins. Shared-config parsers such as bitruapi are aliases, not trackers.
func availableTrackers(cfg app.Config) []string {
	disabled := make(map[string]bool, len(cfg.DisableTrackers))
	for _, raw := range cfg.DisableTrackers {
		if v := strings.ToLower(strings.TrimSpace(raw)); v != "" {
			disabled[v] = true
		}
	}
	isDisabled := func(def app.ParserDef) bool {
		if disabled[strings.ToLower(def.Name)] || disabled[strings.ToLower(def.Section)] {
			return true
		}
		for _, alias := range def.Aliases {
			if disabled[strings.ToLower(alias)] {
				return true
			}
		}
		return false
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(cfg.DisableTrackers)+16)
	add := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" {
			return
		}
		key := strings.ToLower(name)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, name)
	}
	if len(cfg.SyncTrackers) > 0 {
		for _, raw := range cfg.SyncTrackers {
			name := strings.TrimSpace(raw)
			if name == "" {
				continue
			}
			if def, ok := app.ParserDefByName(name); ok {
				if isDisabled(def) {
					continue
				}
				add(def.Name)
			} else {
				if disabled[strings.ToLower(name)] {
					continue
				}
				add(strings.ToLower(name))
			}
		}
	} else {
		for _, def := range app.ParserDefs() {
			if def.SharedConfig || isDisabled(def) {
				continue
			}
			add(def.Name)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		li, lj := strings.ToLower(out[i]), strings.ToLower(out[j])
		if li == lj {
			return out[i] < out[j]
		}
		return li < lj
	})
	return out
}

const jacOrangeProjectLink = "https://github.com/iAHTOH/JacOrange"

func jackettIndexerList(trackers []string) []map[string]any {
	out := make([]map[string]any, 0, len(trackers)+1)
	out = append(out, map[string]any{
		"id":          "all",
		"name":        "JacOrange (all trackers)",
		"description": "Aggregated JacOrange search across all configured trackers",
		"type":        "public",
		"configured":  true,
		"link":        jacOrangeProjectLink,
	})
	for _, name := range trackers {
		out = append(out, map[string]any{
			"id":          name,
			"name":        name,
			"description": "JacOrange tracker: " + name,
			"type":        "public",
			"configured":  true,
			"link":        jacOrangeProjectLink,
		})
	}
	return out
}

// categoryValuesFromQuery collects every category spelling used by
// Jackett/Torznab/Lampa: cat, category, categories, Category[], Category[0],
// category[key] and their case variants.
func categoryValuesFromQuery(q url.Values) []string {
	keys := make([]string, 0, len(q))
	for key := range q {
		lk := strings.ToLower(strings.TrimSpace(key))
		if lk == "cat" || lk == "category" || lk == "categories" ||
			strings.HasPrefix(lk, "category[") || strings.HasPrefix(lk, "categories[") {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	seen := map[string]bool{}
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		for _, raw := range q[key] {
			for _, part := range strings.Split(raw, ",") {
				part = strings.TrimSpace(part)
				if part == "" || seen[part] {
					continue
				}
				seen[part] = true
				out = append(out, part)
			}
		}
	}
	return out
}

// trackerFiltersFromQuery collects Tracker[] / Tracker[0] / Tracker /
// tracker / trackerName values into a flat list.
func trackerFiltersFromQuery(q url.Values) []string {
	keys := make([]string, 0, len(q))
	for key := range q {
		lk := strings.ToLower(strings.TrimSpace(key))
		if lk == "tracker" || lk == "trackers" || lk == "trackername" || strings.HasPrefix(lk, "tracker[") {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	seen := map[string]bool{}
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		for _, raw := range q[key] {
			for _, part := range strings.Split(raw, ",") {
				part = strings.TrimSpace(part)
				key := strings.ToLower(part)
				if part == "" || seen[key] {
					continue
				}
				seen[key] = true
				out = append(out, part)
			}
		}
	}
	return out
}

func filterByTrackers(items []storage.TorrentDetails, wants []string) []storage.TorrentDetails {
	if len(wants) == 0 {
		return items
	}
	wantSet := make(map[string]bool, len(wants))
	for _, raw := range wants {
		for _, part := range strings.Split(raw, ",") {
			if v := strings.ToLower(strings.TrimSpace(part)); v != "" {
				wantSet[v] = true
			}
		}
	}
	if len(wantSet) == 0 {
		return items
	}
	out := make([]storage.TorrentDetails, 0, len(items))
	for _, item := range items {
		matched := false
		for _, name := range strings.Split(asString(item["trackerName"]), ",") {
			if wantSet[strings.ToLower(strings.TrimSpace(name))] {
				matched = true
				break
			}
		}
		if matched {
			out = append(out, item)
		}
	}
	return out
}

func categoryParent(id int) int {
	switch {
	case id >= 2000 && id < 3000:
		return 2000
	case id >= 5000 && id < 6000:
		return 5000
	default:
		return id
	}
}

func filterByCategories(items []storage.TorrentDetails, raw []string) []storage.TorrentDetails {
	want := make(map[int]bool)
	for _, entry := range raw {
		for _, part := range strings.Split(entry, ",") {
			if n, _ := strconv.Atoi(strings.TrimSpace(part)); n > 0 {
				want[n] = true
			}
		}
	}
	if len(want) == 0 {
		return items
	}
	out := make([]storage.TorrentDetails, 0, len(items))
	for _, item := range items {
		ids, _ := categories(item)
		matched := false
		for _, got := range ids {
			for wanted := range want {
				if got == wanted || categoryParent(got) == wanted || got == categoryParent(wanted) {
					matched = true
					break
				}
			}
			if matched {
				break
			}
		}
		if matched {
			out = append(out, item)
		}
	}
	return out
}

var titleSeasonEpisodeRe = regexp.MustCompile(`(?i)(?:[sS](\d{1,2})(?:[eE](\d{1,3}))?|(?:сезон|season)\s*(\d{1,2})|(\d{1,2})\s*(?:сезон|season))`)

func titleSeasonEpisode(title string) (season, episode int) {
	m := titleSeasonEpisodeRe.FindStringSubmatch(title)
	if len(m) == 0 {
		return 0, 0
	}
	if m[1] != "" {
		season, _ = strconv.Atoi(m[1])
		episode, _ = strconv.Atoi(m[2])
		return season, episode
	}
	if m[3] != "" {
		season, _ = strconv.Atoi(m[3])
		return season, 0
	}
	if m[4] != "" {
		season, _ = strconv.Atoi(m[4])
	}
	return season, 0
}

func containsIntValue(vals []int, want int) bool {
	for _, v := range vals {
		if v == want {
			return true
		}
	}
	return false
}

func filterBySeasonEpisode(items []storage.TorrentDetails, season, episode int) []storage.TorrentDetails {
	if season <= 0 && episode <= 0 {
		return items
	}
	out := make([]storage.TorrentDetails, 0, len(items))
	for _, item := range items {
		seasons := intsFrom(item["seasons"])
		ts, te := titleSeasonEpisode(asString(item["title"]))
		if season > 0 {
			if len(seasons) > 0 {
				if !containsIntValue(seasons, season) {
					continue
				}
			} else if ts > 0 && ts != season {
				continue
			}
		}
		if episode > 0 {
			if te > 0 && te != episode {
				continue
			}
		}
		out = append(out, item)
	}
	return out
}

func seasonFromQuery(q url.Values) int {
	if v := firstQueryURL(q, "season"); v != "" {
		if n, _ := strconv.Atoi(strings.TrimSpace(v)); n > 0 {
			return n
		}
	}
	return 0
}

func episodeFromQuery(q url.Values) int {
	if v := firstQueryURL(q, "ep", "episode"); v != "" {
		if n, _ := strconv.Atoi(strings.TrimSpace(v)); n > 0 {
			return n
		}
	}
	return 0
}

func imdbIDFromQuery(q url.Values) string {
	id := strings.TrimSpace(firstQueryURL(q, "imdbid", "imdb_id", "imdbId"))
	if id != "" && isAllDigits(id) {
		id = "tt" + id
	}
	return id
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// resolveIDSearchParams turns query/imdbid ID requests into card-search
// parameters (title/title_original). handled=true means the input was an ID
// query even if resolution failed; the caller then searches with the returned
// (possibly empty) params, which yields an empty answer like upstream.
func (s *Server) resolveIDSearchParams(ctx context.Context, params storage.SearchParams) (storage.SearchParams, bool) {
	if strings.TrimSpace(params.Title) != "" || strings.TrimSpace(params.TitleOriginal) != "" {
		return params, false
	}
	candidate := strings.TrimSpace(params.Query)
	if candidate == "" {
		candidate = strings.TrimSpace(params.ImdbID)
	}
	if candidate == "" {
		return params, false
	}
	normalized, recognized := normalizeSearchID(candidate)
	if !recognized {
		return params, false
	}
	search, alt, found := resolveKPImdb(ctx, normalized)
	params.Query = ""
	params.ImdbID = ""
	params.Title = ""
	params.TitleOriginal = ""
	if found {
		if alt != "" {
			params.Title = alt
		} else {
			params.Title = search
		}
		if search != "" {
			params.TitleOriginal = search
		} else {
			params.TitleOriginal = alt
		}
	}
	return params, true
}

// torznabSubtitleLanguages extracts subtitle language names from the record's
// ffprobe streams. The stored shape varies between []tracks.FFStream, []any
// and decoded JSON maps, so it goes through JSON once.
func torznabSubtitleLanguages(t storage.TorrentDetails) []string {
	raw, ok := t["ffprobe"]
	if !ok || raw == nil {
		return nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var streams []struct {
		CodecType string `json:"codec_type"`
		Tags      *struct {
			Language string `json:"language"`
		} `json:"tags"`
	}
	if err := json.Unmarshal(b, &streams); err != nil {
		return nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, 2)
	for _, stream := range streams {
		if !strings.EqualFold(strings.TrimSpace(stream.CodecType), "subtitle") || stream.Tags == nil {
			continue
		}
		name := subtitleLanguageName(stream.Tags.Language)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

func subtitleLanguageName(code string) string {
	code = strings.ToLower(strings.TrimSpace(strings.Split(code, "-")[0]))
	names := map[string]string{
		"rus": "Russian", "ru": "Russian", "russian": "Russian",
		"ukr": "Ukrainian", "uk": "Ukrainian", "ukrainian": "Ukrainian",
		"eng": "English", "en": "English", "english": "English",
		"deu": "German", "ger": "German", "de": "German", "german": "German",
		"fra": "French", "fre": "French", "fr": "French", "french": "French",
		"spa": "Spanish", "es": "Spanish", "spanish": "Spanish",
		"ita": "Italian", "it": "Italian", "italian": "Italian",
		"por": "Portuguese", "pt": "Portuguese", "portuguese": "Portuguese",
		"pol": "Polish", "pl": "Polish", "polish": "Polish",
		"ces": "Czech", "cze": "Czech", "cs": "Czech", "czech": "Czech",
		"slk": "Slovak", "slo": "Slovak", "sk": "Slovak", "slovak": "Slovak",
		"hun": "Hungarian", "hu": "Hungarian", "hungarian": "Hungarian",
		"ron": "Romanian", "rum": "Romanian", "ro": "Romanian", "romanian": "Romanian",
		"bul": "Bulgarian", "bg": "Bulgarian", "bulgarian": "Bulgarian",
		"srp": "Serbian", "sr": "Serbian", "serbian": "Serbian",
		"hrv": "Croatian", "hr": "Croatian", "croatian": "Croatian",
		"slv": "Slovenian", "sl": "Slovenian", "slovenian": "Slovenian",
		"ell": "Greek", "gre": "Greek", "el": "Greek", "greek": "Greek",
		"tur": "Turkish", "tr": "Turkish", "turkish": "Turkish",
		"ara": "Arabic", "ar": "Arabic", "arabic": "Arabic",
		"heb": "Hebrew", "he": "Hebrew", "hebrew": "Hebrew",
		"fas": "Persian", "per": "Persian", "fa": "Persian", "persian": "Persian",
		"hin": "Hindi", "hi": "Hindi", "hindi": "Hindi",
		"jpn": "Japanese", "ja": "Japanese", "japanese": "Japanese",
		"kor": "Korean", "ko": "Korean", "korean": "Korean",
		"zho": "Chinese", "chi": "Chinese", "zh": "Chinese", "chinese": "Chinese",
		"tha": "Thai", "th": "Thai", "thai": "Thai",
		"vie": "Vietnamese", "vi": "Vietnamese", "vietnamese": "Vietnamese",
		"ind": "Indonesian", "id": "Indonesian", "indonesian": "Indonesian",
		"nld": "Dutch", "dut": "Dutch", "nl": "Dutch", "dutch": "Dutch",
		"swe": "Swedish", "sv": "Swedish", "swedish": "Swedish",
		"nor": "Norwegian", "no": "Norwegian", "norwegian": "Norwegian",
		"dan": "Danish", "da": "Danish", "danish": "Danish",
		"fin": "Finnish", "fi": "Finnish", "finnish": "Finnish",
		"lit": "Lithuanian", "lt": "Lithuanian", "lithuanian": "Lithuanian",
		"lav": "Latvian", "lv": "Latvian", "latvian": "Latvian",
		"est": "Estonian", "et": "Estonian", "estonian": "Estonian",
		"bel": "Belarusian", "be": "Belarusian", "belarusian": "Belarusian",
		"kat": "Georgian", "ka": "Georgian", "georgian": "Georgian",
		"hye": "Armenian", "arm": "Armenian", "hy": "Armenian", "armenian": "Armenian",
		"aze": "Azerbaijani", "az": "Azerbaijani", "azerbaijani": "Azerbaijani",
		"kaz": "Kazakh", "kk": "Kazakh", "kazakh": "Kazakh",
	}
	if name, ok := names[code]; ok {
		return name
	}
	return ""
}

var prowlarrTokenRe = regexp.MustCompile(`\{([^{}:]+):([^{}]*)\}`)

func parseProwlarrQuery(raw string) (clean, imdbID string, season, episode, year int) {
	clean = raw
	for _, m := range prowlarrTokenRe.FindAllStringSubmatch(raw, -1) {
		key := strings.ToLower(strings.TrimSpace(m[1]))
		val := strings.TrimSpace(m[2])
		switch key {
		case "imdbid", "imdb_id":
			imdbID = val
		case "tmdbid", "tmdb_id":
			imdbID = "tmdb" + strings.TrimPrefix(strings.ToLower(val), "tmdb")
		case "season":
			fmt.Sscanf(val, "%d", &season)
		case "episode", "ep":
			fmt.Sscanf(val, "%d", &episode)
		case "year":
			fmt.Sscanf(val, "%d", &year)
		}
	}
	if imdbID != "" && isAllDigits(imdbID) {
		imdbID = "tt" + imdbID
	}
	clean = strings.TrimSpace(prowlarrTokenRe.ReplaceAllString(raw, ""))
	return clean, imdbID, season, episode, year
}
