package pgdb

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"jacorange/internal/p2p"
)

// torrentColumns is the SELECT/INSERT column order used everywhere in this
// package. Keep it in sync with insertTorrentSQL's parameters.
// There is no magnet column: the string is derived from the info-hash, the
// display name and the announce list, and every tracker's own copy of it lives
// in jacorange_torrent_sources.magnet, where the parser put it. Storing it on the torrent
// as well duplicated 125 characters on every source row for 51 MB of heap that
// nothing read back.
const torrentColumns = `btih, title, name, original_name, search_name, search_orig_name,
	release_year, size_bytes, size_name, quality, video_type, voices, languages, seasons,
	types, files, trackers, seeders, leechers, is_private, kp_id, imdb_id, origin,
	raw_meta, created_at, updated_at, seq_id`

// insertTorrentSQL writes one merged record. The row is already merged: this
// statement never has to decide between the old and the new value, it stores
// what Go computed. $28 says whether the content actually changed — only then
// does updated_at move and a new seq_id get handed out, which is what keeps
// the federation delta and /stats honest.
const insertTorrentSQL = `
INSERT INTO jacorange_torrents (` + torrentColumns + `)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26,
        nextval('jacorange_torrents_seq_id_seq'))
ON CONFLICT (btih) DO UPDATE SET
	title            = EXCLUDED.title,
	name             = EXCLUDED.name,
	original_name    = EXCLUDED.original_name,
	search_name      = EXCLUDED.search_name,
	search_orig_name = EXCLUDED.search_orig_name,
	release_year     = EXCLUDED.release_year,
	size_bytes       = EXCLUDED.size_bytes,
	size_name        = EXCLUDED.size_name,
	quality          = EXCLUDED.quality,
	video_type       = EXCLUDED.video_type,
	voices           = EXCLUDED.voices,
	languages        = EXCLUDED.languages,
	seasons          = EXCLUDED.seasons,
	types            = EXCLUDED.types,
	files            = EXCLUDED.files,
	trackers         = EXCLUDED.trackers,
	seeders          = EXCLUDED.seeders,
	leechers         = EXCLUDED.leechers,
	is_private       = EXCLUDED.is_private,
	kp_id            = EXCLUDED.kp_id,
	imdb_id          = EXCLUDED.imdb_id,
	origin           = EXCLUDED.origin,
	raw_meta         = EXCLUDED.raw_meta,
	updated_at       = CASE WHEN $27 THEN EXCLUDED.updated_at ELSE jacorange_torrents.updated_at END,
	seq_id           = CASE WHEN $27 THEN nextval('jacorange_torrents_seq_id_seq') ELSE jacorange_torrents.seq_id END`

// insertSourceSQL records that a tracker carries the torrent. The topic url and
// the magnet belong to the source, not to the torrent: when a second tracker
// picks the same info-hash up, it adds its own row here and the torrent row
// gains an announce URL.
const insertSourceSQL = `
INSERT INTO jacorange_torrent_sources (btih, tracker, topic_url, magnet, seeders, leechers, extra, first_seen, checked_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,now(),now())
ON CONFLICT (btih, tracker) DO UPDATE SET
	topic_url  = CASE WHEN EXCLUDED.topic_url <> '' THEN EXCLUDED.topic_url ELSE jacorange_torrent_sources.topic_url END,
	magnet     = CASE WHEN EXCLUDED.magnet <> '' THEN EXCLUDED.magnet ELSE jacorange_torrent_sources.magnet END,
	seeders    = EXCLUDED.seeders,
	leechers   = EXCLUDED.leechers,
	extra      = jacorange_torrent_sources.extra || EXCLUDED.extra,
	checked_at = now()`

// rowScanner is what pgx.Row and pgx.Rows share.
type rowScanner interface {
	Scan(dest ...any) error
}

// scanRecord reads one row of torrentColumns.
func scanRecord(row rowScanner) (p2p.Record, error) {
	var (
		rec     p2p.Record
		btih    []byte
		files   []byte
		rawMeta []byte
		origin  string
		created time.Time
		updated time.Time
	)
	err := row.Scan(&btih, &rec.Title, &rec.Name, &rec.OriginalName, &rec.SearchName,
		&rec.SearchOrigName, &rec.ReleaseYear, &rec.SizeBytes, &rec.SizeName, &rec.Quality,
		&rec.VideoType, &rec.Voices, &rec.Languages, &rec.Seasons, &rec.Types, &files,
		&rec.Trackers, &rec.Seeders, &rec.Leechers, &rec.IsPrivate, &rec.KpID,
		&rec.ImdbID, &origin, &rawMeta, &created, &updated, &rec.SeqID)
	if err != nil {
		return rec, err
	}
	if len(btih) != 20 {
		return rec, errors.New("pgdb: jacorange_torrents.btih is not 20 bytes")
	}
	copy(rec.Btih[:], btih)
	rec.Origin = p2p.Origin(origin)
	rec.CreatedAt = created.UTC()
	rec.UpdatedAt = updated.UTC()
	if len(files) > 0 {
		var list []p2p.FileEntry
		if err := json.Unmarshal(files, &list); err == nil {
			rec.Files = list
		}
	}
	if len(rawMeta) > 0 {
		var meta map[string]any
		if err := json.Unmarshal(rawMeta, &meta); err == nil && len(meta) > 0 {
			rec.RawMeta = meta
		}
	}
	return rec, nil
}

// recordValues renders a record as the arguments of insertTorrentSQL.
func recordValues(rec p2p.Record, changed bool) []any {
	var files any
	if len(rec.Files) > 0 {
		if b, err := json.Marshal(rec.Files); err == nil {
			files = b
		}
	}
	rawMeta := []byte("{}")
	if len(rec.RawMeta) > 0 {
		if b, err := json.Marshal(rec.RawMeta); err == nil {
			rawMeta = b
		}
	}
	created := rec.CreatedAt
	if created.IsZero() {
		created = time.Now().UTC()
	}
	updated := rec.UpdatedAt
	if updated.IsZero() {
		updated = time.Now().UTC()
	}
	origin := rec.Origin
	if origin == "" {
		origin = p2p.OriginTracker
	}
	return []any{
		rec.Btih[:], rec.Title, rec.Name, rec.OriginalName, rec.SearchName, rec.SearchOrigName,
		rec.ReleaseYear, rec.SizeBytes, rec.SizeName, rec.Quality, rec.VideoType,
		emptyIfNil(rec.Voices), emptyIfNil(rec.Languages), emptyIfNilInt(rec.Seasons),
		emptyIfNil(rec.Types), files, emptyIfNil(rec.Trackers), rec.Seeders, rec.Leechers,
		rec.IsPrivate, rec.KpID, rec.ImdbID, string(origin), rawMeta,
		created.UTC(), updated.UTC(), changed,
	}
}

func emptyIfNil(v []string) []string {
	if len(v) == 0 {
		return []string{}
	}
	return v
}

func emptyIfNilInt(v []int) []int {
	if len(v) == 0 {
		return []int{}
	}
	return v
}

// loadRecords reads the stored rows for a set of info-hashes.
func loadRecords(ctx context.Context, tx pgx.Tx, hashes [][20]byte) (map[[20]byte]p2p.Record, error) {
	out := map[[20]byte]p2p.Record{}
	if len(hashes) == 0 {
		return out, nil
	}
	raw := make([][]byte, 0, len(hashes))
	for _, h := range hashes {
		b := make([]byte, 20)
		copy(b, h[:])
		raw = append(raw, b)
	}
	rows, err := tx.Query(ctx, `SELECT `+torrentColumns+` FROM jacorange_torrents WHERE btih = ANY($1)`, raw)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		rec, err := scanRecord(rows)
		if err != nil {
			return nil, err
		}
		out[rec.Btih] = rec
	}
	return out, rows.Err()
}

// lockHashes serialises writers that touch the same info-hashes. The rows are
// merged in Go, so without this two trackers parsing the same torrent at the
// same moment could each read the old row and the second write would drop what
// the first added. The keys are sorted before locking, which is what keeps two
// concurrent multi-hash batches from deadlocking.
func lockHashes(ctx context.Context, tx pgx.Tx, hashes [][20]byte) error {
	if len(hashes) == 0 {
		return nil
	}
	keys := make([]int64, 0, len(hashes))
	for _, h := range hashes {
		var k int64
		for i := 0; i < 8; i++ {
			k = k<<8 | int64(h[i])
		}
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	// Deduplicate: acquiring the same advisory lock twice is a no-op but the
	// extra rows only cost time.
	uniq := keys[:0]
	for i, k := range keys {
		if i == 0 || k != keys[i-1] {
			uniq = append(uniq, k)
		}
	}
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(k) FROM unnest($1::bigint[]) AS k`, uniq)
	return err
}

// upsertRecords merges records into the store inside one transaction.
func (db *DB) upsertRecords(ctx context.Context, recs []p2p.Record, sources [][]sourceRow) (p2p.UpsertResult, error) {
	var res p2p.UpsertResult
	if len(recs) == 0 {
		return res, nil
	}
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return res, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	res, err = db.upsertRecordsTx(ctx, tx, recs, sources)
	if err != nil {
		return res, err
	}
	if err := tx.Commit(ctx); err != nil {
		return res, err
	}
	db.invalidateMaster()
	return res, nil
}

// upsertRecordsTx merges records into the store inside a transaction the
// caller owns. sources[i] describes the tracker rows for recs[i] and may be nil
// (a record the DHT spider or a federation bundle produced has no tracker
// behind it).
//
// Duplicates inside the batch are merged with each other first: two topic urls
// that carry the same info-hash are one torrent with two sources, not two
// rows fighting over the same primary key.
func (db *DB) upsertRecordsTx(ctx context.Context, tx pgx.Tx, recs []p2p.Record, sources [][]sourceRow) (p2p.UpsertResult, error) {
	var res p2p.UpsertResult
	if len(recs) == 0 {
		return res, nil
	}
	now := time.Now().UTC()

	// Collapse the batch by info-hash, keeping the order the records arrived in
	// so the write order is deterministic.
	type pending struct {
		rec     p2p.Record
		sources []sourceRow
	}
	order := make([][20]byte, 0, len(recs))
	byHash := map[[20]byte]*pending{}
	for i, rec := range recs {
		if rec.Btih == ([20]byte{}) {
			continue
		}
		p, ok := byHash[rec.Btih]
		if !ok {
			p = &pending{rec: rec}
			byHash[rec.Btih] = p
			order = append(order, rec.Btih)
		} else {
			p.rec = mergeRecord(p.rec, rec, now)
		}
		if i < len(sources) {
			p.sources = append(p.sources, sources[i]...)
		}
	}
	if len(byHash) == 0 {
		return res, nil
	}

	// Writers that touch the same info-hashes are serialised: the merge happens
	// in Go, so without the lock two trackers parsing the same torrent at once
	// could each read the old row and the second write would drop what the
	// first added.
	if err := lockHashes(ctx, tx, order); err != nil {
		return res, err
	}
	existing, err := loadRecords(ctx, tx, order)
	if err != nil {
		return res, err
	}

	batch := &pgx.Batch{}
	for _, hash := range order {
		p := byHash[hash]
		rec := p.rec
		old, found := existing[hash]
		changed := true
		if found {
			rec = mergeRecord(old, rec, now)
			changed = contentChanged(old, rec)
		}
		switch {
		case !found:
			res.Inserted++
			if rec.CreatedAt.IsZero() {
				rec.CreatedAt = now
			}
			rec.UpdatedAt = now
		case changed:
			res.Updated++
			rec.CreatedAt = old.CreatedAt
			rec.UpdatedAt = now
		default:
			res.Unchanged++
			rec.CreatedAt = old.CreatedAt
			rec.UpdatedAt = old.UpdatedAt
		}
		batch.Queue(insertTorrentSQL, recordValues(rec, changed)...)
		for _, src := range p.sources {
			extra := []byte("{}")
			if len(src.extra) > 0 {
				if b, err := json.Marshal(src.extra); err == nil {
					extra = b
				}
			}
			hashBytes := make([]byte, 20)
			copy(hashBytes, hash[:])
			batch.Queue(insertSourceSQL, hashBytes, src.tracker, src.topicURL, src.magnet,
				src.seeders, src.leechers, extra)
		}
	}
	br := tx.SendBatch(ctx, batch)
	for i := 0; i < batch.Len(); i++ {
		if _, err := br.Exec(); err != nil {
			_ = br.Close()
			return res, err
		}
	}
	if err := br.Close(); err != nil {
		return res, err
	}
	return res, nil
}

// UpsertRecords is the p2p.Store entry point: records the DHT spider, the
// federation and the tracker parsers hand over, without source rows.
func (db *DB) UpsertRecords(recs []p2p.Record) (p2p.UpsertResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	return db.upsertRecords(ctx, recs, nil)
}

// mergeRecord folds incoming into cur. Rank decides who wins a field both know:
// a tracker's title beats the file name the DHT metadata carries, while a field
// only the other side has is always taken over. Arrays are united, never
// replaced — every announce URL any source has seen belongs to the torrent.
func mergeRecord(cur, incoming p2p.Record, now time.Time) p2p.Record {
	out := cur
	curRank := cur.Origin.Rank()
	inRank := incoming.Origin.Rank()

	pickText := func(a, b string) string {
		if a != "" && curRank > inRank {
			return a
		}
		if b != "" {
			return b
		}
		return a
	}
	pickInt := func(a, b int) int {
		if a != 0 && curRank > inRank {
			return a
		}
		if b != 0 {
			return b
		}
		return a
	}
	pickInt64 := func(a, b int64) int64 {
		if a != 0 && curRank > inRank {
			return a
		}
		if b != 0 {
			return b
		}
		return a
	}

	out.Title = pickText(cur.Title, incoming.Title)
	out.Name = pickText(cur.Name, incoming.Name)
	out.OriginalName = pickText(cur.OriginalName, incoming.OriginalName)
	out.SearchName = pickText(cur.SearchName, incoming.SearchName)
	out.SearchOrigName = pickText(cur.SearchOrigName, incoming.SearchOrigName)
	out.ReleaseYear = pickInt(cur.ReleaseYear, incoming.ReleaseYear)
	out.SizeBytes = pickInt64(cur.SizeBytes, incoming.SizeBytes)
	out.SizeName = pickText(cur.SizeName, incoming.SizeName)
	out.Quality = pickInt(cur.Quality, incoming.Quality)
	out.VideoType = pickText(cur.VideoType, incoming.VideoType)
	out.KpID = pickText(cur.KpID, incoming.KpID)
	out.ImdbID = pickText(cur.ImdbID, incoming.ImdbID)
	// rec.Magnet is not merged: it is derived from the info-hash, the name and
	// the announce list, rebuild on the way out (convert.go), and the tracker's
	// own string lives in jacorange_torrent_sources.
	out.Origin = p2p.BetterOrigin(cur.Origin, incoming.Origin)
	out.IsPrivate = cur.IsPrivate || incoming.IsPrivate
	out.Voices = unionStrings(cur.Voices, incoming.Voices)
	out.Languages = unionStrings(cur.Languages, incoming.Languages)
	out.Types = unionStrings(cur.Types, incoming.Types)
	out.Seasons = unionInts(cur.Seasons, incoming.Seasons)
	out.Trackers = unionStrings(cur.Trackers, incoming.Trackers)
	if len(incoming.Files) > 0 && (len(cur.Files) == 0 || inRank >= curRank) {
		out.Files = incoming.Files
	}
	// Seeder counts move in both directions between trackers; the row keeps the
	// best number any of them reported, the per-tracker rows keep the detail.
	if incoming.Seeders > cur.Seeders {
		out.Seeders = incoming.Seeders
	}
	if incoming.Leechers > cur.Leechers {
		out.Leechers = incoming.Leechers
	}
	out.RawMeta = mergeMeta(cur.RawMeta, incoming.RawMeta)
	if out.CreatedAt.IsZero() {
		out.CreatedAt = incoming.CreatedAt
	} else if !incoming.CreatedAt.IsZero() && incoming.CreatedAt.Before(out.CreatedAt) {
		out.CreatedAt = incoming.CreatedAt
	}
	if incoming.UpdatedAt.After(out.UpdatedAt) {
		out.UpdatedAt = incoming.UpdatedAt
	}
	if out.UpdatedAt.IsZero() {
		out.UpdatedAt = now
	}
	return out
}

// mergeMeta folds two raw_meta maps. Incoming keys win, with one exception:
// the tracks analyzer owns the ffprobe verdict, and a parser re-parsing a
// bucket must not reset a probe that is already done (MergeTorrent zeroes
// ffprobe_tryingdata whenever a magnet looks different, and with announce URLs
// aggregated per torrent that happens on every parse).
func mergeMeta(cur, incoming map[string]any) map[string]any {
	if len(cur) == 0 && len(incoming) == 0 {
		return nil
	}
	out := make(map[string]any, len(cur)+len(incoming))
	// _sn/_so are columns (search_name, search_orig_name): recordKeys keeps
	// new writes from putting them into raw_meta, and a merge must not carry an
	// old row's copy forward either.
	for k, v := range cur {
		if k == "_sn" || k == "_so" {
			continue
		}
		out[k] = v
	}
	owned := []string{"ffprobe", "ffprobe_tryingdata"}
	keep := map[string]any{}
	for _, k := range owned {
		if v, ok := cur[k]; ok {
			keep[k] = v
		}
	}
	for k, v := range incoming {
		if k == "_sn" || k == "_so" {
			continue
		}
		out[k] = v
	}
	for k, v := range keep {
		out[k] = v
	}
	return out
}

// contentChanged reports whether the merge changed anything a client or the
// federation cares about. Magnet and timestamps are derived, so a re-parse that
// only rebuilds those is not an update. Seeder counts are deliberately not
// content either: they move on every parse, and a delta that only says "250
// instead of 249" would push every torrent back through the federation every
// time any tracker is re-read. The new numbers are still written — only
// updated_at and seq_id stay put (filedb.MergeTorrent calls them "quiet"
// fields for the same reason).
func contentChanged(a, b p2p.Record) bool {
	if a.Title != b.Title || a.Name != b.Name || a.OriginalName != b.OriginalName ||
		a.SearchName != b.SearchName || a.SearchOrigName != b.SearchOrigName ||
		a.ReleaseYear != b.ReleaseYear || a.SizeBytes != b.SizeBytes || a.SizeName != b.SizeName ||
		a.Quality != b.Quality || a.VideoType != b.VideoType || a.KpID != b.KpID ||
		a.ImdbID != b.ImdbID || a.IsPrivate != b.IsPrivate || a.Origin != b.Origin {
		return true
	}
	if !equalStrings(a.Voices, b.Voices) || !equalStrings(a.Languages, b.Languages) ||
		!equalStrings(a.Types, b.Types) || !equalStrings(a.Trackers, b.Trackers) ||
		!equalInts(a.Seasons, b.Seasons) {
		return true
	}
	if !equalFiles(a.Files, b.Files) {
		return true
	}
	return !equalMeta(a.RawMeta, b.RawMeta)
}

func unionStrings(a, b []string) []string {
	if len(b) == 0 {
		return a
	}
	out := make([]string, 0, len(a)+len(b))
	seen := map[string]struct{}{}
	for _, list := range [][]string{a, b} {
		for _, v := range list {
			v = strings.TrimSpace(v)
			if v == "" {
				continue
			}
			if _, ok := seen[v]; ok {
				continue
			}
			seen[v] = struct{}{}
			out = append(out, v)
		}
	}
	return out
}

func unionInts(a, b []int) []int {
	if len(b) == 0 {
		return a
	}
	out := make([]int, 0, len(a)+len(b))
	seen := map[int]struct{}{}
	for _, list := range [][]int{a, b} {
		for _, v := range list {
			if _, ok := seen[v]; ok {
				continue
			}
			seen[v] = struct{}{}
			out = append(out, v)
		}
	}
	return out
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func equalInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func equalFiles(a, b []p2p.FileEntry) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Path != b[i].Path || a[i].Length != b[i].Length {
			return false
		}
	}
	return true
}

// equalMeta compares two raw_meta maps through their JSON form: encoding/json
// sorts object keys, so the byte comparison is independent of map iteration
// order and of whether a number came back from the database as float64.
func equalMeta(a, b map[string]any) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	ja, erra := json.Marshal(normalizeMeta(a))
	jb, errb := json.Marshal(normalizeMeta(b))
	if erra != nil || errb != nil {
		return false
	}
	return string(ja) == string(jb)
}

// normalizeMeta drops keys with nil values, which the JSON round trip through
// the database cannot preserve anyway.
func normalizeMeta(m map[string]any) map[string]any {
	if len(m) == 0 {
		return map[string]any{}
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		if v == nil {
			continue
		}
		out[k] = normalizeValue(v)
	}
	return out
}

func normalizeValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		return normalizeMeta(x)
	case []any:
		out := make([]any, len(x))
		for i, it := range x {
			out[i] = normalizeValue(it)
		}
		return out
	case int:
		return float64(x)
	case int32:
		return float64(x)
	case int64:
		return float64(x)
	case []string:
		out := make([]any, len(x))
		for i, s := range x {
			out[i] = s
		}
		return out
	case []int:
		out := make([]any, len(x))
		for i, n := range x {
			out[i] = float64(n)
		}
		return out
	default:
		return v
	}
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
