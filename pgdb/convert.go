package pgdb

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"jacorange/core"
	"jacorange/filedb"
	"jacorange/internal/p2p"
)

// This file is the seam between the two shapes a torrent has in jacorange:
//
//   - filedb.TorrentDetails — the map every parser produces and every endpoint
//     reads, unchanged from the bucket-file days;
//   - p2p.Record — the row the btih-keyed schema stores.
//
// The mapping is deliberately total in both directions: a record written by a
// parser must come back with every key it had, or the merge in the parser (which
// is shared with the file backend) would see a field disappear and start
// rewriting rows that did not change.

// sourceRow is one tracker that carries a torrent: the topic page, the magnet
// that tracker served, the seeders it reports.
type sourceRow struct {
	tracker  string
	topicURL string
	magnet   string
	seeders  int
	leechers int
	extra    map[string]any
}

// recordFromDetails converts a parser record into the btih-keyed model. The
// record must carry a magnet with a decodable info-hash — that is the only
// identifier the schema has, and a record without one cannot be stored.
func recordFromDetails(url string, t filedb.TorrentDetails, fallbackUpdate time.Time) (p2p.Record, []sourceRow, error) {
	magnet := strings.TrimSpace(asString(t["magnet"]))
	if magnet == "" {
		return p2p.Record{}, nil, fmt.Errorf("record %q has no magnet", url)
	}
	btih, ok := core.MagnetBTIH(magnet)
	if !ok {
		return p2p.Record{}, nil, fmt.Errorf("record %q has no decodable info-hash in its magnet", url)
	}

	rec := p2p.Record{
		Btih:           btih,
		Title:          asString(t["title"]),
		Name:           asString(t["name"]),
		OriginalName:   asString(t["originalname"]),
		SearchName:     asString(t["_sn"]),
		SearchOrigName: asString(t["_so"]),
		ReleaseYear:    asInt(t["relased"]),
		SizeBytes:      asInt64(t["size"]),
		SizeName:       asString(t["sizeName"]),
		Quality:        asInt(t["quality"]),
		VideoType:      asString(t["videotype"]),
		Voices:         asStringSlice(t["voices"]),
		Languages:      asStringSlice(t["languages"]),
		Types:          asStringSlice(t["types"]),
		Seasons:        asIntSlice(t["seasons"]),
		Files:          toFileEntries(t["files"]),
		Seeders:        asInt(t["sid"]),
		Leechers:       asInt(t["pir"]),
		KpID:           asString(t["kp_id"]),
		ImdbID:         asString(t["imdb_id"]),
		Magnet:         magnet,
		Origin:         p2p.OriginTracker,
	}
	if rec.SearchName == "" {
		rec.SearchName = fallbackSearchName(rec.Name, rec.Title)
	}
	if rec.SearchOrigName == "" {
		rec.SearchOrigName = fallbackSearchName(rec.OriginalName, rec.Name, rec.Title)
	}

	// Announce URLs: what the magnet carries plus any explicit list on the
	// record, with account credentials stripped. The same list is what the DHT
	// export reads, so a passkey can never leave the machine through a bundle.
	_, _, magnetTrackers := core.ParseMagnet(magnet)
	announces := append(magnetTrackers, asStringSlice(t["trackers"])...)
	rec.Trackers = core.CleanAnnounceList(announces)

	// raw_meta keeps everything that has no column, so the record round-trips.
	meta := make(map[string]any, len(t))
	for k, v := range t {
		if _, ok := recordKeys[k]; ok {
			continue
		}
		meta[k] = v
	}
	if len(meta) > 0 {
		rec.RawMeta = meta
	}
	if ct, ok := parseTimeValue(t["createTime"]); ok {
		rec.CreatedAt = ct
	}
	if ut, ok := parseTimeValue(t["updateTime"]); ok {
		rec.UpdatedAt = ut
	} else if !fallbackUpdate.IsZero() {
		rec.UpdatedAt = fallbackUpdate.UTC()
	}
	if ct, ok := parseTimeValue(t["_created"]); ok && rec.CreatedAt.IsZero() {
		rec.CreatedAt = ct
	}

	// Sources: the tracker name may already be an aggregate ("rutracker,
	// kinozal") when the record came back from a read of a merged row. The
	// first name owns the topic url; the rest keep their own (existing) one.
	names := splitTrackerNames(asString(t["trackerName"]))
	if len(names) == 1 && isOriginLabel(names[0]) {
		// "dht"/"bep44" is what a read hands out for a torrent no tracker has.
		// It is not a tracker, and a re-save must not invent a source for it.
		names = nil
	}
	sources := make([]sourceRow, 0, len(names))
	for i, name := range names {
		src := sourceRow{
			tracker:  name,
			seeders:  rec.Seeders,
			leechers: rec.Leechers,
			magnet:   magnet,
		}
		if i == 0 {
			src.topicURL = url
		}
		sources = append(sources, src)
	}
	return rec, sources, nil
}

// isOriginLabel reports whether a tracker name is really the placeholder the
// read path puts on a torrent that no tracker indexes.
func isOriginLabel(s string) bool {
	switch s {
	case "dht", "bep44":
		return true
	}
	return false
}

// detailsFromRecord rebuilds the parser-facing record map from a stored row.
//
// src is the tracker that carries the torrent, and the record describes *that
// tracker's* copy of it — its topic url, its name, its seeder count and its own
// magnet. That is what the bucket map has always held (one entry per url) and
// what the parsers rely on: they look their own topic url up in the map to
// decide whether a torrent is new. src is nil for a torrent no tracker has
// (spider/federation only); the caller then supplies a synthetic url.
func detailsFromRecord(rec p2p.Record, src *sourceRow, peerPoints []string) filedb.TorrentDetails {
	t := filedb.TorrentDetails{}
	for k, v := range rec.RawMeta {
		t[k] = v
	}
	hexHash := core.EncodeBTIH(rec.Btih)

	setStr := func(k, v string) {
		if v != "" {
			t[k] = v
		}
	}
	setStr("title", rec.Title)
	setStr("name", rec.Name)
	setStr("originalname", rec.OriginalName)
	setStr("_sn", rec.SearchName)
	setStr("_so", rec.SearchOrigName)
	setStr("sizeName", rec.SizeName)
	setStr("videotype", rec.VideoType)
	setStr("kp_id", rec.KpID)
	setStr("imdb_id", rec.ImdbID)
	if rec.ReleaseYear != 0 {
		t["relased"] = rec.ReleaseYear
	}
	if rec.SizeBytes != 0 {
		// float64: a record read back from JSON always has float64 here, and
		// filedb's asFloat/asInt only understand float64.
		t["size"] = float64(rec.SizeBytes)
	}
	if rec.Quality != 0 {
		t["quality"] = rec.Quality
	}
	if len(rec.Voices) > 0 {
		t["voices"] = append([]string(nil), rec.Voices...)
	}
	if len(rec.Languages) > 0 {
		t["languages"] = append([]string(nil), rec.Languages...)
	}
	if len(rec.Types) > 0 {
		t["types"] = append([]string(nil), rec.Types...)
	}
	if len(rec.Seasons) > 0 {
		seasons := make([]int, len(rec.Seasons))
		copy(seasons, rec.Seasons)
		t["seasons"] = seasons
	}
	if len(rec.Trackers) > 0 {
		// The announce list of the whole torrent, already stripped of account
		// credentials. The search output builds its magnet from it (search.go),
		// so a client gets every tracker this node has seen, not just the one
		// that served this record.
		t["trackers"] = append([]string(nil), rec.Trackers...)
	}
	if len(rec.Files) > 0 {
		files := make([]map[string]any, 0, len(rec.Files))
		for _, f := range rec.Files {
			files = append(files, map[string]any{"path": f.Path, "length": f.Length})
		}
		t["files"] = files
	}
	if !rec.CreatedAt.IsZero() {
		t["createTime"] = rec.CreatedAt.UTC().Format(time.RFC3339Nano)
	}
	if !rec.UpdatedAt.IsZero() {
		t["updateTime"] = rec.UpdatedAt.UTC().Format(time.RFC3339Nano)
	}

	var magnet string
	if src != nil {
		setStr("url", src.topicURL)
		if src.tracker != "" {
			t["trackerName"] = src.tracker
		} else if label := originLabel(rec.Origin); label != "" {
			t["trackerName"] = label
		}
		if src.seeders > 0 {
			t["sid"] = src.seeders
		}
		if src.leechers > 0 {
			t["pir"] = src.leechers
		}
		// The tracker's own magnet is what the parser wrote, so a re-parse sees
		// the string it produced and MergeTorrent does not treat the record as
		// changed. The full announce list is rebuilt by the search merge, and
		// this node's peer address is added on the way out (see search.go).
		magnet = src.magnet
	}
	if magnet == "" {
		if src == nil {
			if label := originLabel(rec.Origin); label != "" {
				t["trackerName"] = label
			}
			if rec.Seeders > 0 {
				t["sid"] = rec.Seeders
			}
			if rec.Leechers > 0 {
				t["pir"] = rec.Leechers
			}
		}
		magnet = core.BuildMagnet(hexHash, magnetName(rec), rec.Trackers, peerPoints)
	}
	if magnet != "" {
		t["magnet"] = magnet
	}
	return t
}

// syntheticURL is the stand-in for a torrent that no tracker indexes: the map
// key a bucket read hands out (and the "url" the search output shows, which a
// client can feed straight to its torrent engine).
func syntheticURL(rec p2p.Record) string {
	return core.BuildMagnet(core.EncodeBTIH(rec.Btih), magnetName(rec), rec.Trackers, nil)
}

// magnetName is the display name for the magnet: the parser's name when there
// is one, the raw info-dict name otherwise (a spider record).
func magnetName(rec p2p.Record) string {
	if rec.Name != "" {
		return rec.Name
	}
	if rec.Title != "" {
		return rec.Title
	}
	return rec.OriginalName
}

func originLabel(o p2p.Origin) string {
	switch o {
	case p2p.OriginTracker:
		return ""
	case p2p.OriginSpider, p2p.OriginDHT:
		return "dht"
	case p2p.OriginBundle:
		return "bep44"
	default:
		return ""
	}
}

// recordKeys are the record keys that live in a column (or drive one); what is
// left over goes into raw_meta untouched.
var recordKeys = map[string]struct{}{
	"trackerName": {}, "url": {}, "title": {}, "name": {}, "originalname": {},
	"_sn": {}, "_so": {}, "relased": {}, "size": {}, "sizeName": {},
	"createTime": {}, "updateTime": {}, "_created": {},
	"sid": {}, "pir": {}, "magnet": {}, "videotype": {}, "quality": {},
	"voices": {}, "seasons": {}, "languages": {}, "kp_id": {}, "imdb_id": {},
	"types": {}, "trackers": {}, "files": {},
}

func fallbackSearchName(values ...string) string {
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			if sn := core.SearchName(v); sn != "" {
				return sn
			}
		}
	}
	return ""
}

// splitTrackerNames splits the aggregated trackerName a merged row carries
// ("rutracker, kinozal") back into the individual trackers.
func splitTrackerNames(s string) []string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" || containsString(out, p) {
			continue
		}
		out = append(out, p)
	}
	return out
}

func containsString(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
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

// toFileEntries normalises whatever a record called "files" into the shape the
// files column stores: [{path, length}].
func toFileEntries(v any) []p2p.FileEntry {
	switch x := v.(type) {
	case []p2p.FileEntry:
		return x
	case []map[string]any:
		out := make([]p2p.FileEntry, 0, len(x))
		for _, m := range x {
			out = append(out, p2p.FileEntry{Path: asString(m["path"]), Length: asInt64(m["length"])})
		}
		return out
	case []any:
		out := make([]p2p.FileEntry, 0, len(x))
		for _, it := range x {
			switch f := it.(type) {
			case p2p.FileEntry:
				out = append(out, f)
			case map[string]any:
				out = append(out, p2p.FileEntry{Path: asString(f["path"]), Length: asInt64(f["length"])})
			case string:
				if f = strings.TrimSpace(f); f != "" {
					out = append(out, p2p.FileEntry{Path: f})
				}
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
