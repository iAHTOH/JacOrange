package pgdb

import (
	"encoding/json"
	"strings"
	"time"

	"jacred/core"
	"jacred/filedb"
)

// rowColumns is the SELECT/INSERT column order used everywhere in this package.
// Keep it in sync with insertSQL's placeholders.
const rowColumns = `id, bucket_key, tracker, url, title, name, original_title,
	relased, size, size_name, create_time, update_time, sid, pir, magnet, videotype,
	quality, voices, seasons, languages, kp_id, imdb_id, types, search_name, search_orig, raw_meta`

// insertSQL upserts one torrent. ON CONFLICT (url) is the dedup rule between
// trackers that share a URL: the newest record replaces the older one, while
// create_time/update_time never move backwards (that is the same invariant
// MergeTorrent keeps in the bucket model).
const insertSQL = `
INSERT INTO torrents (` + rowColumns + `)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26)
ON CONFLICT (url) DO UPDATE SET
	bucket_key     = EXCLUDED.bucket_key,
	tracker        = EXCLUDED.tracker,
	title          = EXCLUDED.title,
	name           = EXCLUDED.name,
	original_title = EXCLUDED.original_title,
	relased        = EXCLUDED.relased,
	size           = EXCLUDED.size,
	size_name      = EXCLUDED.size_name,
	create_time    = GREATEST(EXCLUDED.create_time, torrents.create_time),
	update_time    = GREATEST(EXCLUDED.update_time, torrents.update_time),
	sid            = EXCLUDED.sid,
	pir            = EXCLUDED.pir,
	magnet         = EXCLUDED.magnet,
	videotype      = EXCLUDED.videotype,
	quality        = EXCLUDED.quality,
	voices         = EXCLUDED.voices,
	seasons        = EXCLUDED.seasons,
	languages      = EXCLUDED.languages,
	kp_id          = EXCLUDED.kp_id,
	imdb_id        = EXCLUDED.imdb_id,
	types          = EXCLUDED.types,
	search_name    = EXCLUDED.search_name,
	search_orig    = EXCLUDED.search_orig,
	raw_meta       = EXCLUDED.raw_meta`

// torrentRow is one row of the torrents table.
type torrentRow struct {
	ID            string
	BucketKey     string
	Tracker       string
	URL           string
	Title         string
	Name          string
	OriginalTitle string
	Relased       int32
	Size          int64
	SizeName      string
	CreateTime    *time.Time
	UpdateTime    *time.Time
	Sid           int32
	Pir           int32
	Magnet        string
	VideoType     string
	Quality       int32
	Voices        []string
	Seasons       []int32
	Languages     []string
	KpID          string
	ImdbID        string
	Types         []string
	SearchName    string
	SearchOrig    string
	RawMeta       []byte
}

// scanTargets returns the scan destinations in rowColumns order.
func (r *torrentRow) scanTargets() []any {
	return []any{
		&r.ID, &r.BucketKey, &r.Tracker, &r.URL, &r.Title, &r.Name, &r.OriginalTitle,
		&r.Relased, &r.Size, &r.SizeName, &r.CreateTime, &r.UpdateTime, &r.Sid, &r.Pir,
		&r.Magnet, &r.VideoType, &r.Quality, &r.Voices, &r.Seasons, &r.Languages,
		&r.KpID, &r.ImdbID, &r.Types, &r.SearchName, &r.SearchOrig, &r.RawMeta,
	}
}

// toMap rebuilds the TorrentDetails record a parser would have written: the
// dedicated columns first, then raw_meta for everything else. Sparse semantics
// (empty/zero fields are absent) mirror TorrentRecord.ToMap, which is what the
// file backend stores.
func (r torrentRow) toMap() filedb.TorrentDetails {
	t := filedb.TorrentDetails{}
	if len(r.RawMeta) > 0 {
		var meta map[string]any
		if err := json.Unmarshal(r.RawMeta, &meta); err == nil {
			for k, v := range meta {
				t[k] = v
			}
		}
	}
	set := func(k, v string) {
		if v != "" {
			t[k] = v
		}
	}
	set("trackerName", r.Tracker)
	set("url", r.URL)
	set("title", r.Title)
	set("name", r.Name)
	set("originalname", r.OriginalTitle)
	set("sizeName", r.SizeName)
	set("magnet", r.Magnet)
	set("videotype", r.VideoType)
	if r.Relased != 0 {
		t["relased"] = int(r.Relased)
	}
	if r.Size != 0 {
		// float64, not int64: a bucket read back from JSON always has float64
		// here, and filedb's asFloat/asInt helpers only understand float64.
		t["size"] = float64(r.Size)
	}
	if r.Sid != 0 {
		t["sid"] = int(r.Sid)
	}
	if r.Pir != 0 {
		t["pir"] = int(r.Pir)
	}
	if r.Quality != 0 {
		t["quality"] = int(r.Quality)
	}
	if len(r.Voices) > 0 {
		t["voices"] = append([]string(nil), r.Voices...)
	}
	if len(r.Seasons) > 0 {
		seasons := make([]int, 0, len(r.Seasons))
		for _, s := range r.Seasons {
			seasons = append(seasons, int(s))
		}
		t["seasons"] = seasons
	}
	if len(r.Languages) > 0 {
		t["languages"] = append([]string(nil), r.Languages...)
	}
	if len(r.Types) > 0 {
		t["types"] = append([]string(nil), r.Types...)
	}
	if r.KpID != "" {
		t["kp_id"] = r.KpID
	}
	if r.ImdbID != "" {
		t["imdb_id"] = r.ImdbID
	}
	if r.CreateTime != nil && !r.CreateTime.IsZero() {
		t["createTime"] = r.CreateTime.UTC().Format(time.RFC3339Nano)
	}
	if r.UpdateTime != nil && !r.UpdateTime.IsZero() {
		t["updateTime"] = r.UpdateTime.UTC().Format(time.RFC3339Nano)
	}
	return t
}

// dedicatedKeys are the map keys stored in their own column; everything else
// goes into raw_meta.
var dedicatedKeys = map[string]struct{}{
	"trackerName": {}, "url": {}, "title": {}, "name": {}, "originalname": {},
	"relased": {}, "size": {}, "sizeName": {}, "createTime": {}, "updateTime": {},
	"sid": {}, "pir": {}, "magnet": {}, "videotype": {}, "quality": {},
	"voices": {}, "seasons": {}, "languages": {}, "kp_id": {}, "imdb_id": {}, "types": {},
}

// rowValues builds the 26 INSERT arguments for one torrent.
//
// searchName/searchOrig are the two parts of the bucket key, not the record's
// _sn/_so: the file backend indexes buckets by key parts (fastdb), and the
// exact-match path of the search relies on that. _sn/_so stay in raw_meta so
// the record round-trips unchanged.
func rowValues(bucketKey, searchName, searchOrig, url string, t filedb.TorrentDetails, fallbackUpdate time.Time) []any {
	meta := map[string]any{}
	for k, v := range t {
		if _, ok := dedicatedKeys[k]; ok {
			continue
		}
		meta[k] = v
	}
	metaJSON, err := json.Marshal(meta)
	if err != nil {
		metaJSON = []byte("{}")
	}
	var createTime, updateTime *time.Time
	if ct, ok := parseTimeValue(t["createTime"]); ok {
		createTime = &ct
	}
	if ut, ok := parseTimeValue(t["updateTime"]); ok {
		updateTime = &ut
	} else if !fallbackUpdate.IsZero() {
		fb := fallbackUpdate.UTC()
		updateTime = &fb
	}
	seasons := toInt32Array(t["seasons"])
	voices := toTextArray(t["voices"])
	languages := toTextArray(t["languages"])
	types := toTextArray(t["types"])
	if voices == nil {
		voices = []string{}
	}
	if languages == nil {
		languages = []string{}
	}
	if types == nil {
		types = []string{}
	}
	if seasons == nil {
		seasons = []int32{}
	}
	return []any{
		core.MD5(url), bucketKey, valueString(t["trackerName"]), url,
		valueString(t["title"]), valueString(t["name"]), valueString(t["originalname"]),
		int32(valueInt(t["relased"])), valueInt64(t["size"]), valueString(t["sizeName"]),
		createTime, updateTime, int32(valueInt(t["sid"])), int32(valueInt(t["pir"])),
		valueString(t["magnet"]), valueString(t["videotype"]), int32(valueInt(t["quality"])),
		voices, seasons, languages,
		valueString(t["kp_id"]), valueString(t["imdb_id"]), types,
		searchName, searchOrig, metaJSON,
	}
}

// bucketKeyParts splits a bucket key into its two search aliases.
func bucketKeyParts(key string) (string, string) {
	if i := strings.IndexByte(key, ':'); i >= 0 {
		return key[:i], key[i+1:]
	}
	return key, ""
}

func valueString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case nil:
		return ""
	default:
		return ""
	}
}

func valueInt(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int32:
		return int(x)
	case int64:
		return int(x)
	case float64:
		return int(x)
	case json.Number:
		i, _ := x.Int64()
		return int(i)
	case string:
		return atoi(x)
	default:
		return 0
	}
}

func valueInt64(v any) int64 {
	switch x := v.(type) {
	case int:
		return int64(x)
	case int32:
		return int64(x)
	case int64:
		return x
	case float64:
		return int64(x)
	case json.Number:
		i, _ := x.Int64()
		return i
	case string:
		return int64(atoi(x))
	default:
		return 0
	}
}

func atoi(s string) int {
	s = strings.TrimSpace(s)
	n := 0
	neg := false
	for i, c := range s {
		if i == 0 && (c == '-' || c == '+') {
			neg = c == '-'
			continue
		}
		if c < '0' || c > '9' {
			break
		}
		n = n*10 + int(c-'0')
	}
	if neg {
		return -n
	}
	return n
}

// toTextArray accepts what a TorrentDetails map may hold for an array field:
// []string (what UpdateFullDetails writes), []any (what JSON decoding yields)
// or a comma-separated string (legacy records).
func toTextArray(v any) []string {
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		out := make([]string, 0, len(x))
		for _, it := range x {
			if s, ok := it.(string); ok {
				out = append(out, s)
			} else if it != nil {
				out = append(out, valueStringAny(it))
			}
		}
		return out
	case string:
		if strings.TrimSpace(x) == "" {
			return nil
		}
		parts := strings.Split(x, ",")
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
		return out
	default:
		return nil
	}
}

func toInt32Array(v any) []int32 {
	switch x := v.(type) {
	case []int:
		out := make([]int32, 0, len(x))
		for _, it := range x {
			out = append(out, int32(it))
		}
		return out
	case []int32:
		return x
	case []any:
		out := make([]int32, 0, len(x))
		for _, it := range x {
			out = append(out, int32(valueInt(it)))
		}
		return out
	case string:
		if strings.TrimSpace(x) == "" {
			return nil
		}
		parts := strings.Split(x, ",")
		out := make([]int32, 0, len(parts))
		for _, p := range parts {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, int32(atoi(p)))
			}
		}
		return out
	default:
		return nil
	}
}

func valueStringAny(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// parseTimeValue reads a timestamp out of a record field. Records store times
// as RFC3339 strings (see filedb.parseDotNetTime for the accepted layouts).
func parseTimeValue(v any) (time.Time, bool) {
	switch x := v.(type) {
	case string:
		if x == "" {
			return time.Time{}, false
		}
		return filedb.ParseTime(x)
	case time.Time:
		if x.IsZero() {
			return time.Time{}, false
		}
		return x.UTC(), true
	default:
		return time.Time{}, false
	}
}
