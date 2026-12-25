package pgdb

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"jacorange/core"
	"jacorange/filedb"
)

// rowColumns is the SELECT/INSERT column order used everywhere in this
// package. Keep it in sync with insertSQL's placeholders.
const rowColumns = `id, tracker, url, title, original_title, relased, size,
	create_time, update_time, sid, pir, magnet, videotype, quality, voices, seasons,
	kp_id, imdb_id, types, raw_meta, bucket_key, btih, seq_id`

// insertSQL upserts one tracker posting.
//
// ON CONFLICT (url) is the dedup rule the brief asks for: a url belongs to one
// posting, so a re-parse of the same topic updates the row instead of adding
// one. create_time/update_time never move backwards — that is the same
// invariant filedb.MergeTorrent keeps in the bucket model.
//
// seq_id is the federation's publication cursor and only moves when the
// content actually changed: seeder counts, a re-parsed magnet or a newer
// update_time are written but stay quiet, or every torrent would be
// re-published to the federation on every parse cycle.
const insertSQL = `
INSERT INTO torrents (` + rowColumns + `)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,
        coalesce($23::bigint, nextval('torrents_seq_id_seq')))
ON CONFLICT (url) DO UPDATE SET
	id             = EXCLUDED.id,
	tracker        = EXCLUDED.tracker,
	title          = EXCLUDED.title,
	original_title = EXCLUDED.original_title,
	relased        = EXCLUDED.relased,
	size           = EXCLUDED.size,
	create_time    = GREATEST(torrents.create_time, EXCLUDED.create_time),
	update_time    = GREATEST(torrents.update_time, EXCLUDED.update_time),
	sid            = EXCLUDED.sid,
	pir            = EXCLUDED.pir,
	magnet         = EXCLUDED.magnet,
	videotype      = EXCLUDED.videotype,
	quality        = EXCLUDED.quality,
	voices         = EXCLUDED.voices,
	seasons        = EXCLUDED.seasons,
	kp_id          = EXCLUDED.kp_id,
	imdb_id        = EXCLUDED.imdb_id,
	types          = EXCLUDED.types,
	raw_meta       = EXCLUDED.raw_meta,
	bucket_key     = EXCLUDED.bucket_key,
	btih           = EXCLUDED.btih,
	seq_id         = CASE WHEN (torrents.tracker, torrents.bucket_key, torrents.title,
	                            torrents.original_title, torrents.relased, torrents.size,
	                            torrents.magnet, torrents.videotype, torrents.quality,
	                            torrents.voices, torrents.seasons, torrents.kp_id,
	                            torrents.imdb_id, torrents.types, torrents.raw_meta,
	                            torrents.btih)
	                           IS DISTINCT FROM
	                           (EXCLUDED.tracker, EXCLUDED.bucket_key, EXCLUDED.title,
	                            EXCLUDED.original_title, EXCLUDED.relased, EXCLUDED.size,
	                            EXCLUDED.magnet, EXCLUDED.videotype, EXCLUDED.quality,
	                            EXCLUDED.voices, EXCLUDED.seasons, EXCLUDED.kp_id,
	                            EXCLUDED.imdb_id, EXCLUDED.types, EXCLUDED.raw_meta,
	                            EXCLUDED.btih)
	                      THEN nextval('torrents_seq_id_seq')
	                      ELSE torrents.seq_id END`

// row is one row of the torrents table.
type row struct {
	ID            string
	Tracker       string
	URL           string
	Title         string
	OriginalTitle string
	Relased       int32
	Size          int64
	CreateTime    *time.Time
	UpdateTime    *time.Time
	Sid           int32
	Pir           int32
	Magnet        string
	VideoType     string
	Quality       int32
	Voices        []string
	Seasons       []int32
	KpID          string
	ImdbID        string
	Types         []string
	RawMeta       []byte
	BucketKey     string
	Btih          []byte
	SeqID         int64
}

// scanTargets returns the scan destinations in rowColumns order.
func (r *row) scanTargets() []any {
	return []any{
		&r.ID, &r.Tracker, &r.URL, &r.Title, &r.OriginalTitle, &r.Relased, &r.Size,
		&r.CreateTime, &r.UpdateTime, &r.Sid, &r.Pir, &r.Magnet, &r.VideoType, &r.Quality,
		&r.Voices, &r.Seasons, &r.KpID, &r.ImdbID, &r.Types, &r.RawMeta, &r.BucketKey,
		&r.Btih, &r.SeqID,
	}
}

// scanRow reads one row of rowColumns.
func scanRow(sc interface{ Scan(dest ...any) error }) (row, error) {
	var r row
	if err := sc.Scan(r.scanTargets()...); err != nil {
		return r, err
	}
	return r, nil
}

// toMap rebuilds the parser-facing record map from a stored row: the columns
// first, raw_meta for everything that has no column. Sparse semantics
// (empty/zero fields are absent) mirror filedb.TorrentRecord.ToMap, which is
// what the bucket files hold — the parsers compare a re-parsed record against
// this map, so a field that changed shape would look like a change on every
// parse.
func (r row) toMap() filedb.TorrentDetails {
	t := filedb.TorrentDetails{}
	if len(r.RawMeta) > 0 {
		var meta map[string]any
		if err := json.Unmarshal(r.RawMeta, &meta); err == nil {
			for k, v := range meta {
				t[k] = v
			}
		}
	}
	// The list fields that live in raw_meta come back as JSON arrays; the
	// record map has always held them as []string (voices and types are columns
	// and arrive as text[]), so they are normalised here once.
	for _, k := range []string{"languages", "trackers"} {
		if v, ok := t[k]; ok {
			t[k] = asStringSlice(v)
		}
	}
	// raw_meta carries the keys with no column (the parsed name among them);
	// the columns win over them, they are the source of truth.
	set := func(k, v string) {
		if v != "" {
			t[k] = v
		}
	}
	sn, so := bucketKeyParts(r.BucketKey)
	set("_sn", sn)
	set("_so", so)
	set("trackerName", r.Tracker)
	set("url", r.URL)
	set("title", r.Title)
	set("originalname", r.OriginalTitle)
	set("magnet", r.Magnet)
	set("videotype", r.VideoType)
	set("kp_id", r.KpID)
	set("imdb_id", r.ImdbID)
	if r.Relased != 0 {
		t["relased"] = int(r.Relased)
	}
	if r.Size != 0 {
		// float64, not int64: a record read back from JSON always has float64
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
	if len(r.Types) > 0 {
		t["types"] = append([]string(nil), r.Types...)
	}
	if r.CreateTime != nil && !r.CreateTime.IsZero() {
		t["createTime"] = r.CreateTime.UTC().Format(time.RFC3339Nano)
	}
	if r.UpdateTime != nil && !r.UpdateTime.IsZero() {
		t["updateTime"] = r.UpdateTime.UTC().Format(time.RFC3339Nano)
	}
	return t
}

// columnKeys are the record keys that live in their own column; everything
// else goes into raw_meta. _sn/_so are deliberately absent: they are the two
// halves of bucket_key, so keeping a copy in raw_meta would only let a stale
// one survive a move to another bucket.
var columnKeys = map[string]struct{}{
	"trackerName": {}, "url": {}, "title": {}, "originalname": {},
	"relased": {}, "size": {}, "createTime": {}, "updateTime": {},
	"sid": {}, "pir": {}, "magnet": {}, "videotype": {}, "quality": {},
	"voices": {}, "seasons": {}, "kp_id": {}, "imdb_id": {}, "types": {},
	"_sn": {}, "_so": {},
}

// rowFromMap renders one record of a bucket as a row of the table.
//
// bucketKey is the key the caller saved the record under (the two search
// aliases joined by a colon), url the topic url — the identity of the row.
func rowFromMap(bucketKey, url string, t filedb.TorrentDetails, fallbackUpdate time.Time) row {
	r := row{
		ID:            core.MD5(url),
		BucketKey:     bucketKey,
		URL:           url,
		Tracker:       asString(t["trackerName"]),
		Title:         asString(t["title"]),
		Relased:       int32(asInt(t["relased"])),
		Size:          asInt64(t["size"]),
		Sid:           int32(asInt(t["sid"])),
		Pir:           int32(asInt(t["pir"])),
		Magnet:        asString(t["magnet"]),
		VideoType:     asString(t["videotype"]),
		Quality:       int32(asInt(t["quality"])),
		Voices:        asStringSlice(t["voices"]),
		Seasons:       int32Slice(asIntSlice(t["seasons"])),
		KpID:          asString(t["kp_id"]),
		ImdbID:        asString(t["imdb_id"]),
		Types:         asStringSlice(t["types"]),
		OriginalTitle: asString(t["originalname"]),
	}
	if ct, ok := parseTimeValue(t["createTime"]); ok {
		ct = ct.UTC()
		r.CreateTime = &ct
	} else if ct, ok := parseTimeValue(t["_created"]); ok {
		ct = ct.UTC()
		r.CreateTime = &ct
	}
	if ut, ok := parseTimeValue(t["updateTime"]); ok {
		ut = ut.UTC()
		r.UpdateTime = &ut
	} else if !fallbackUpdate.IsZero() {
		ut := fallbackUpdate.UTC()
		r.UpdateTime = &ut
	}
	if btih, ok := core.MagnetBTIH(r.Magnet); ok {
		r.Btih = append([]byte(nil), btih[:]...)
	}

	meta := make(map[string]any, len(t))
	for k, v := range t {
		if _, ok := columnKeys[k]; ok {
			continue
		}
		if v == nil {
			continue
		}
		meta[k] = v
	}
	if len(meta) > 0 {
		if b, err := json.Marshal(meta); err == nil {
			r.RawMeta = b
		}
	}
	return r
}

// values renders the row as the arguments of insertSQL.
func (r row) values() []any {
	meta := r.RawMeta
	if len(meta) == 0 {
		meta = []byte("{}")
	}
	var seq any
	if r.SeqID > 0 {
		seq = r.SeqID
	}
	return []any{
		r.ID, r.Tracker, r.URL, r.Title, r.OriginalTitle, r.Relased, r.Size,
		r.CreateTime, r.UpdateTime, r.Sid, r.Pir, r.Magnet, r.VideoType, r.Quality,
		emptyIfNil(r.Voices), emptyIfNilInt(r.Seasons), r.KpID, r.ImdbID,
		emptyIfNil(r.Types), meta, r.BucketKey, r.Btih, seq,
	}
}

func emptyIfNil(v []string) []string {
	if len(v) == 0 {
		return []string{}
	}
	return v
}

func emptyIfNilInt(v []int32) []int32 {
	if len(v) == 0 {
		return []int32{}
	}
	return v
}

func int32Slice(in []int) []int32 {
	if len(in) == 0 {
		return nil
	}
	out := make([]int32, 0, len(in))
	for _, v := range in {
		out = append(out, int32(v))
	}
	return out
}

// torrentKey is the search alias pair a record is filed under; it is what the
// bucket-file backend called the bucket key, and what the parser passes to
// SaveBucket.
func torrentKey(sn, so string) string {
	if sn == "" {
		sn = so
	}
	if so == "" {
		so = sn
	}
	return sn + ":" + so
}

// bucketKeyParts splits a bucket key back into its two aliases.
func bucketKeyParts(key string) (string, string) {
	if i := strings.IndexByte(key, ':'); i >= 0 {
		return key[:i], key[i+1:]
	}
	return key, ""
}

// --- value coercion ---------------------------------------------------------
//
// A TorrentDetails map comes out of a parser (Go types) or out of JSON (float64,
// []any). These helpers accept both so the conversion never depends on where
// the record came from.

func asString(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case nil:
		return ""
	case float64:
		if x == float64(int64(x)) {
			return fmt.Sprintf("%d", int64(x))
		}
		return fmt.Sprintf("%v", x)
	case int:
		return fmt.Sprintf("%d", x)
	case int64:
		return fmt.Sprintf("%d", x)
	case bool:
		if x {
			return "true"
		}
		return "false"
	default:
		return ""
	}
}

func asInt(v any) int {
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
		n, _ := x.Int64()
		return int(n)
	case string:
		return atoi(x)
	default:
		return 0
	}
}

func asInt64(v any) int64 {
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
		n, _ := x.Int64()
		return n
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

func asStringSlice(v any) []string {
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		out := make([]string, 0, len(x))
		for _, it := range x {
			if s, ok := it.(string); ok {
				if s = strings.TrimSpace(s); s != "" {
					out = append(out, s)
				}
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

func asIntSlice(v any) []int {
	switch x := v.(type) {
	case []int:
		return x
	case []int32:
		out := make([]int, 0, len(x))
		for _, it := range x {
			out = append(out, int(it))
		}
		return out
	case []any:
		out := make([]int, 0, len(x))
		for _, it := range x {
			out = append(out, asInt(it))
		}
		return out
	case string:
		if strings.TrimSpace(x) == "" {
			return nil
		}
		parts := strings.Split(x, ",")
		out := make([]int, 0, len(parts))
		for _, p := range parts {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, atoi(p))
			}
		}
		return out
	default:
		return nil
	}
}

// parseTimeValue reads a timestamp out of a record field. Records store times
// as RFC3339 strings.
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
