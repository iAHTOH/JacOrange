package pgdb

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"jacorange/core"
	"jacorange/internal/p2p"
	"jacorange/storage"
)

// p2p.Store: the persistence the DHT spider and the BEP 44 federation need.
//
// The table is flat — one row per tracker posting — while the network thinks
// in info-hashes: two trackers carrying the same release are two rows with the
// same btih. Every method below therefore groups by btih on the way out (one
// p2p.Record per info-hash, with the rows' fields united) and on the way in
// folds an incoming record into the rows that already carry its btih, or
// creates one row of its own when nothing has the torrent yet.

var _ p2p.Store = (*DB)(nil)

// isPrivateExpr reads the private flag out of raw_meta. The flag has no column
// of its own: it is a property of the announce list, and only the P2P side
// ever looks at it.
const isPrivateExpr = `lower(coalesce(raw_meta->>'is_private', '')) IN ('true','t','1')`

// KnownInfoHashes answers which of the given info-hashes the store already
// holds. It is the spider's admission filter: querying the DHT for metadata of
// a torrent that is already indexed is wasted work.
func (db *DB) KnownInfoHashes(hashes [][20]byte) ([]bool, error) {
	out := make([]bool, len(hashes))
	if len(hashes) == 0 {
		return out, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	rows, err := db.pool.Query(ctx,
		`SELECT DISTINCT btih FROM torrents WHERE btih = ANY($1)`, hashBytes(hashes))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	known := make(map[[20]byte]struct{}, len(hashes))
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if len(raw) != 20 {
			continue
		}
		var h [20]byte
		copy(h[:], raw)
		known[h] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i, h := range hashes {
		_, out[i] = known[h]
	}
	return out, nil
}

// InfoHashes streams every info-hash in the store to fn. It is called once at
// start by the P2P engine, which keeps the set in RAM so that DHT traffic never
// causes a query per hash.
func (db *DB) InfoHashes(fn func(hash [20]byte, private bool) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	rows, err := db.pool.Query(ctx, `
		SELECT btih, bool_or(`+isPrivateExpr+`)
		  FROM torrents
		 WHERE btih IS NOT NULL
		 GROUP BY btih`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			raw     []byte
			private bool
		)
		if err := rows.Scan(&raw, &private); err != nil {
			return err
		}
		if len(raw) != 20 {
			continue
		}
		var h [20]byte
		copy(h[:], raw)
		if err := fn(h, private); err != nil {
			return err
		}
	}
	return rows.Err()
}

// FreshInfoHashes returns the public info-hashes that changed most recently.
//
// Recency is seq_id, not update_time: seq_id only moves when a row's content
// changed, which is what "announce this one to the DHT" means, and the btree on
// it makes the query an index scan.
func (db *DB) FreshInfoHashes(limit int) ([][20]byte, error) {
	if limit <= 0 {
		limit = 25
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	rows, err := db.pool.Query(ctx, `
		WITH latest AS (
			SELECT DISTINCT ON (btih) btih, seq_id
			  FROM torrents
			 WHERE btih IS NOT NULL
			 ORDER BY btih, seq_id DESC
		)
		SELECT l.btih
		  FROM latest l
		 WHERE NOT EXISTS (
		       SELECT 1 FROM torrents p
		        WHERE p.btih = l.btih AND `+isPrivateExpr+`
		 )
		 ORDER BY l.seq_id DESC
		 LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out [][20]byte
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if len(raw) != 20 {
			continue
		}
		var h [20]byte
		copy(h[:], raw)
		out = append(out, h)
	}
	return out, rows.Err()
}

// InfoHashCount is the number of distinct torrents in the index, reported by
// /stats.
func (db *DB) InfoHashCount() (int64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var n int64
	err := db.pool.QueryRow(ctx, `SELECT count(DISTINCT btih) FROM torrents WHERE btih IS NOT NULL`).Scan(&n)
	return n, err
}

// Delta returns the records whose publication cursor moved past afterSeq,
// ordered by seq_id. It is the federation's outbound queue: seq_id only moves
// when a row's content actually changed, so a re-parse that produced the same
// data never re-publishes it. Rows of one info-hash are folded into a single
// record — the federation speaks about torrents, not about tracker postings.
func (db *DB) Delta(afterSeq int64, limit int) ([]p2p.Record, error) {
	if limit <= 0 || limit > 5000 {
		limit = 500
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	rows, err := db.pool.Query(ctx,
		`SELECT `+rowColumns+` FROM torrents
		  WHERE seq_id > $1 AND btih IS NOT NULL
		  ORDER BY seq_id LIMIT $2`, afterSeq, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var (
		out   []p2p.Record
		index = map[[20]byte]int{}
	)
	for rows.Next() {
		r, err := scanRow(rows)
		if err != nil {
			return nil, err
		}
		rec, ok := recordFromRow(r)
		if !ok {
			continue
		}
		if i, seen := index[rec.Btih]; seen {
			out[i] = mergeRecord(out[i], rec, rec.UpdatedAt)
			if rec.SeqID > out[i].SeqID {
				out[i].SeqID = rec.SeqID
			}
			continue
		}
		index[rec.Btih] = len(out)
		out = append(out, rec)
	}
	return out, rows.Err()
}

// Peers lists the federation members whose signed record has not expired yet.
func (db *DB) Peers(limit int) ([]p2p.Peer, error) {
	if limit <= 0 {
		limit = 200
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	rows, err := db.pool.Query(ctx, `
		SELECT public_key, addr, name, seq, last_seen, valid_until, active, trust_level
		  FROM p2p_peers
		 WHERE valid_until > now()
		 ORDER BY last_seen DESC
		 LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []p2p.Peer
	for rows.Next() {
		var (
			peer p2p.Peer
			key  []byte
		)
		if err := rows.Scan(&key, &peer.Addr, &peer.Name, &peer.Seq,
			&peer.LastSeen, &peer.ValidUntil, &peer.Active, &peer.TrustLevel); err != nil {
			return nil, err
		}
		if len(key) != 32 {
			continue
		}
		copy(peer.PublicKey[:], key)
		out = append(out, peer)
	}
	return out, rows.Err()
}

// UpsertPeer stores a peer record. It only ever grows: a record signed with an
// older sequence number must not roll back what the node has already seen.
func (db *DB) UpsertPeer(peer p2p.Peer) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err := db.pool.Exec(ctx, `
		INSERT INTO p2p_peers (public_key, addr, name, seq, last_seen, valid_until, active, trust_level)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
		ON CONFLICT (public_key) DO UPDATE SET
			addr        = CASE WHEN EXCLUDED.seq >= p2p_peers.seq THEN EXCLUDED.addr ELSE p2p_peers.addr END,
			name        = CASE WHEN EXCLUDED.seq >= p2p_peers.seq THEN EXCLUDED.name ELSE p2p_peers.name END,
			seq         = GREATEST(p2p_peers.seq, EXCLUDED.seq),
			last_seen   = EXCLUDED.last_seen,
			valid_until = CASE WHEN EXCLUDED.seq >= p2p_peers.seq
			                   THEN EXCLUDED.valid_until ELSE p2p_peers.valid_until END,
			active      = EXCLUDED.active,
			trust_level = EXCLUDED.trust_level`,
		peer.PublicKey[:], peer.Addr, peer.Name, peer.Seq, peer.LastSeen, peer.ValidUntil, peer.Active, trustLevel(peer.TrustLevel))
	return err
}

// trustLevel clamps a peer's trust to the two levels the consumer implements.
func trustLevel(n int) int {
	if n >= 2 {
		return 2
	}
	return 1
}

// DeletePeer drops a peer whose record expired or was revoked.
func (db *DB) DeletePeer(publicKey []byte) error {
	if len(publicKey) != 32 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err := db.pool.Exec(ctx, `DELETE FROM p2p_peers WHERE public_key = $1`, publicKey)
	return err
}

// UpsertRecords is the p2p.Store write entry point: records the DHT spider,
// the federation and the tracker parsers hand over, without a tracker url.
//
// A record whose info-hash the store already carries is folded into every row
// of that torrent: the network can add a file list, an announce URL or a size
// the tracker page did not show, and it must never overwrite what a tracker
// reported. A torrent nobody indexed yet becomes one row of its own, with the
// magnet standing in for the topic url.
func (db *DB) UpsertRecords(recs []p2p.Record) (p2p.UpsertResult, error) {
	var res p2p.UpsertResult
	if len(recs) == 0 {
		return res, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	now := time.Now().UTC()
	// Fold the batch itself first: a bundle that names the same info-hash
	// twice is one torrent, not two writes fighting over the same rows.
	order := make([][20]byte, 0, len(recs))
	byHash := map[[20]byte]p2p.Record{}
	for _, rec := range recs {
		if rec.Btih == ([20]byte{}) {
			continue
		}
		if cur, ok := byHash[rec.Btih]; ok {
			byHash[rec.Btih] = mergeRecord(cur, rec, now)
			continue
		}
		byHash[rec.Btih] = rec
		order = append(order, rec.Btih)
	}
	if len(order) == 0 {
		return res, nil
	}

	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return res, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	batch := &pgx.Batch{}
	queued := 0
	queue := func(r row) {
		batch.Queue(insertSQL, r.values()...)
		queued++
	}

	existingByHash, err := rowsByBtihMany(ctx, tx, order)
	if err != nil {
		return res, err
	}
	for _, hash := range order {
		rec := byHash[hash]
		existing := existingByHash[hash]
		if len(existing) == 0 {
			queue(rowFromRecord(rec, now))
			res.Inserted++
			continue
		}
		changed := false
		for _, r := range existing {
			merged := applyRecord(r, rec, now)
			if rowContentEqual(r, merged) {
				continue
			}
			queue(merged)
			changed = true
		}
		if changed {
			res.Updated++
		} else {
			res.Unchanged++
		}
	}
	if queued == 0 {
		return res, nil
	}
	br := tx.SendBatch(ctx, batch)
	for i := 0; i < queued; i++ {
		if _, err := br.Exec(); err != nil {
			_ = br.Close()
			return res, err
		}
	}
	if err := br.Close(); err != nil {
		return res, err
	}
	if err := tx.Commit(ctx); err != nil {
		return res, err
	}
	db.invalidateMaster()
	return res, nil
}

// rowsByBtihMany loads every posting of the given info-hashes in one query,
// avoiding an N+1 round trip when a batch arrives from the spider/federation.
func rowsByBtihMany(ctx context.Context, tx pgx.Tx, hashes [][20]byte) (map[[20]byte][]row, error) {
	out := make(map[[20]byte][]row, len(hashes))
	if len(hashes) == 0 {
		return out, nil
	}
	rows, err := tx.Query(ctx,
		`SELECT `+rowColumns+` FROM torrents WHERE btih = ANY($1) ORDER BY update_time NULLS LAST, url`,
		hashBytes(hashes))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		r, err := scanRow(rows)
		if err != nil {
			return nil, err
		}
		if len(r.Btih) != 20 {
			continue
		}
		var key [20]byte
		copy(key[:], r.Btih)
		out[key] = append(out[key], r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// queryer is satisfied by both pgx.Tx and *pgxpool.Pool, letting the one
// btih query serve transactions and ordinary indexed lookups.
type queryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// rowsByBtihQ loads every posting of one torrent from q.
func rowsByBtihQ(ctx context.Context, q queryer, btih [20]byte) ([]row, error) {
	rows, err := q.Query(ctx,
		`SELECT `+rowColumns+` FROM torrents WHERE btih = $1 ORDER BY update_time NULLS LAST, url`,
		append([]byte(nil), btih[:]...))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []row
	for rows.Next() {
		r, err := scanRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// rowsByBtih loads every posting of one torrent inside a transaction.
func rowsByBtih(ctx context.Context, tx pgx.Tx, btih [20]byte) ([]row, error) {
	return rowsByBtihQ(ctx, tx, btih)
}

// recordFromRow renders a stored row as the info-hash-keyed record the P2P
// engine works with.
func recordFromRow(r row) (p2p.Record, bool) {
	if len(r.Btih) != 20 {
		return p2p.Record{}, false
	}
	var rec p2p.Record
	copy(rec.Btih[:], r.Btih)

	meta := map[string]any{}
	if len(r.RawMeta) > 0 {
		_ = json.Unmarshal(r.RawMeta, &meta)
	}
	sn, so := bucketKeyParts(r.BucketKey)

	rec.Title = r.Title
	rec.Name = asString(meta["name"])
	rec.OriginalName = r.OriginalTitle
	rec.SearchName = sn
	rec.SearchOrigName = so
	rec.ReleaseYear = int(r.Relased)
	rec.SizeBytes = r.Size
	rec.SizeName = asString(meta["sizeName"])
	rec.Quality = int(r.Quality)
	rec.VideoType = r.VideoType
	rec.Voices = append([]string(nil), r.Voices...)
	rec.Languages = asStringSlice(meta["languages"])
	rec.Types = append([]string(nil), r.Types...)
	rec.Seasons = int32ToInts(r.Seasons)
	rec.Files = fileEntries(meta["files"])
	rec.Trackers = recordTrackers(r.Magnet, meta["trackers"])
	rec.Seeders = int(r.Sid)
	rec.Leechers = int(r.Pir)
	rec.IsPrivate = isPrivateValue(meta["is_private"])
	rec.KpID = r.KpID
	rec.ImdbID = r.ImdbID
	rec.Magnet = r.Magnet
	rec.Origin = p2p.Origin(asString(meta["origin"]))
	if rec.Origin == "" {
		rec.Origin = p2p.OriginTracker
	}
	rec.RawMeta = meta
	rec.SeqID = r.SeqID
	if r.CreateTime != nil {
		rec.CreatedAt = r.CreateTime.UTC()
	}
	if r.UpdateTime != nil {
		rec.UpdatedAt = r.UpdateTime.UTC()
	}
	return rec, true
}

// rowFromRecord creates the row of a torrent no tracker has ever posted:
// there is no topic url, so the magnet is the identity.
func rowFromRecord(rec p2p.Record, now time.Time) row {
	t := storage.TorrentDetails{}
	name := rec.Name
	if name == "" {
		name = rec.Title
	}
	original := rec.OriginalName
	magnet := rec.Magnet
	if magnet == "" {
		magnet = core.BuildMagnet(core.EncodeBTIH(rec.Btih), name, rec.Trackers, nil)
	}
	t["url"] = magnet
	t["magnet"] = magnet
	t["title"] = rec.Title
	t["name"] = name
	t["originalname"] = original
	t["trackerName"] = originLabel(rec.Origin)
	if rec.ReleaseYear != 0 {
		t["relased"] = rec.ReleaseYear
	}
	if rec.SizeBytes != 0 {
		t["size"] = float64(rec.SizeBytes)
	}
	if rec.Quality != 0 {
		t["quality"] = rec.Quality
	}
	if rec.VideoType != "" {
		t["videotype"] = rec.VideoType
	}
	if len(rec.Voices) > 0 {
		t["voices"] = rec.Voices
	}
	if len(rec.Types) > 0 {
		t["types"] = rec.Types
	}
	if len(rec.Seasons) > 0 {
		t["seasons"] = rec.Seasons
	}
	if len(rec.Languages) > 0 {
		t["languages"] = rec.Languages
	}
	if len(rec.Files) > 0 {
		t["files"] = filesToMaps(rec.Files)
	}
	if len(rec.Trackers) > 0 {
		t["trackers"] = rec.Trackers
	}
	if rec.SizeName != "" {
		t["sizeName"] = rec.SizeName
	}
	if rec.KpID != "" {
		t["kp_id"] = rec.KpID
	}
	if rec.ImdbID != "" {
		t["imdb_id"] = rec.ImdbID
	}
	if rec.Seeders > 0 {
		t["sid"] = rec.Seeders
	}
	if rec.Leechers > 0 {
		t["pir"] = rec.Leechers
	}
	if rec.IsPrivate {
		t["is_private"] = true
	}
	t["origin"] = string(rec.Origin)
	created := rec.CreatedAt
	if created.IsZero() {
		created = now
	}
	updated := rec.UpdatedAt
	if updated.IsZero() {
		updated = now
	}
	t["createTime"] = created.UTC().Format(time.RFC3339Nano)
	t["updateTime"] = updated.UTC().Format(time.RFC3339Nano)

	key := torrentKey(fallbackSearchName(name, rec.Title, original), fallbackSearchName(original, name, rec.Title))
	r := rowFromMap(key, magnet, t, updated)
	r.Btih = append([]byte(nil), rec.Btih[:]...)
	return r
}

// applyRecord folds what the network knows about a torrent into one existing
// posting. It only ever adds: a tracker's title, size or announce list is what
// the user sees, and a record from the DHT must not replace it.
func applyRecord(r row, rec p2p.Record, now time.Time) row {
	t := r.toMap()
	setIfEmpty := func(k, v string) {
		if asString(t[k]) == "" && v != "" {
			t[k] = v
		}
	}
	setIfEmpty("title", rec.Title)
	setIfEmpty("name", rec.Name)
	setIfEmpty("originalname", rec.OriginalName)
	setIfEmpty("sizeName", rec.SizeName)
	setIfEmpty("videotype", rec.VideoType)
	setIfEmpty("kp_id", rec.KpID)
	setIfEmpty("imdb_id", rec.ImdbID)
	if asInt(t["relased"]) == 0 && rec.ReleaseYear != 0 {
		t["relased"] = rec.ReleaseYear
	}
	if asInt64(t["size"]) == 0 && rec.SizeBytes != 0 {
		t["size"] = float64(rec.SizeBytes)
	}
	if asInt(t["quality"]) == 0 && rec.Quality != 0 {
		t["quality"] = rec.Quality
	}
	if v := unionStrings(asStringSlice(t["voices"]), rec.Voices); len(v) > 0 {
		t["voices"] = v
	}
	if v := unionStrings(asStringSlice(t["types"]), rec.Types); len(v) > 0 {
		t["types"] = v
	}
	if v := unionStrings(asStringSlice(t["languages"]), rec.Languages); len(v) > 0 {
		t["languages"] = v
	}
	if v := unionInts(asIntSlice(t["seasons"]), rec.Seasons); len(v) > 0 {
		t["seasons"] = v
	}
	if v := unionStrings(asStringSlice(t["trackers"]), rec.Trackers); len(v) > 0 {
		t["trackers"] = v
	}
	if len(rec.Files) > 0 && len(fileEntries(t["files"])) == 0 {
		t["files"] = filesToMaps(rec.Files)
	}
	if rec.Seeders > asInt(t["sid"]) {
		t["sid"] = rec.Seeders
	}
	if rec.Leechers > asInt(t["pir"]) {
		t["pir"] = rec.Leechers
	}
	if rec.IsPrivate {
		t["is_private"] = true
	}
	cur := p2p.Origin(asString(t["origin"]))
	if rec.Origin != "" && p2p.BetterOrigin(cur, rec.Origin) != cur {
		t["origin"] = string(rec.Origin)
	}
	if asString(t["magnet"]) == "" && rec.Magnet != "" {
		t["magnet"] = rec.Magnet
	}
	for k, v := range rec.RawMeta {
		if v == nil {
			continue
		}
		if _, exists := t[k]; exists {
			continue
		}
		t[k] = v
	}
	out := rowFromMap(r.BucketKey, r.URL, t, now)
	out.ID = r.ID
	// An update must not push create_time forward: it is when the torrent was
	// first seen.
	if r.CreateTime != nil && (out.CreateTime == nil || out.CreateTime.After(*r.CreateTime)) {
		ct := r.CreateTime.UTC()
		out.CreateTime = &ct
	}
	return out
}

// rowContentEqual compares the fields a write can change. Timestamps and
// seeder counts are deliberately not part of it: a record that only carries
// fresher numbers leaves the row (and its seq_id) alone.
func rowContentEqual(a, b row) bool {
	if a.Tracker != b.Tracker || a.URL != b.URL || a.Title != b.Title ||
		a.OriginalTitle != b.OriginalTitle || a.Relased != b.Relased || a.Size != b.Size ||
		a.Magnet != b.Magnet || a.VideoType != b.VideoType || a.Quality != b.Quality ||
		a.KpID != b.KpID || a.ImdbID != b.ImdbID || a.BucketKey != b.BucketKey {
		return false
	}
	if !bytes.Equal(a.Btih, b.Btih) || !equalStrings(a.Voices, b.Voices) ||
		!equalInt32s(a.Seasons, b.Seasons) || !equalStrings(a.Types, b.Types) {
		return false
	}
	return equalMetaJSON(a.RawMeta, b.RawMeta)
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
	// Seeder counts move in both directions between trackers; the record keeps
	// the best number any of them reported, the rows keep the detail.
	if incoming.Seeders > cur.Seeders {
		out.Seeders = incoming.Seeders
	}
	if incoming.Leechers > cur.Leechers {
		out.Leechers = incoming.Leechers
	}
	if out.Magnet == "" {
		out.Magnet = incoming.Magnet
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
// the tracks analyzer owns the ffprobe verdict, and a re-parse must not reset a
// probe that is already done (MergeTorrent zeroes ffprobe_tryingdata whenever a
// magnet looks different).
func mergeMeta(cur, incoming map[string]any) map[string]any {
	if len(cur) == 0 && len(incoming) == 0 {
		return nil
	}
	out := make(map[string]any, len(cur)+len(incoming))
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

// equalMetaJSON compares two raw_meta payloads through their JSON form.
// encoding/json sorts object keys, so the byte comparison is independent of map
// iteration order and of whether a number came back from the database as
// float64.
func equalMetaJSON(a, b []byte) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	var ma, mb map[string]any
	if len(a) > 0 && json.Unmarshal(a, &ma) != nil {
		return false
	}
	if len(b) > 0 && json.Unmarshal(b, &mb) != nil {
		return false
	}
	ja, erra := json.Marshal(normalizeMeta(ma))
	jb, errb := json.Marshal(normalizeMeta(mb))
	if erra != nil || errb != nil {
		return false
	}
	return string(ja) == string(jb)
}

// normalizeMeta drops keys with nil values, which the JSON round trip through
// the database cannot preserve anyway, and turns every number into float64.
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

func equalInt32s(a, b []int32) bool {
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

func int32ToInts(in []int32) []int {
	if len(in) == 0 {
		return nil
	}
	out := make([]int, 0, len(in))
	for _, v := range in {
		out = append(out, int(v))
	}
	return out
}

// recordTrackers is the announce list of a torrent: the tracker list the
// parsers write plus whatever the magnet itself carries.
func recordTrackers(magnet string, raw any) []string {
	out := unionStrings(nil, asStringSlice(raw))
	if magnet != "" {
		_, _, fromMagnet := core.ParseMagnet(magnet)
		out = unionStrings(out, fromMagnet)
	}
	return out
}

func isPrivateValue(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		switch x {
		case "true", "t", "1", "TRUE", "True":
			return true
		}
	}
	return false
}

// fileEntries normalises whatever a record called "files" into the shape the
// P2P layer works with: [{path, length}].
func fileEntries(v any) []p2p.FileEntry {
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
				if s := asString(f); s != "" {
					out = append(out, p2p.FileEntry{Path: s})
				}
			}
		}
		return out
	default:
		return nil
	}
}

func filesToMaps(files []p2p.FileEntry) []map[string]any {
	out := make([]map[string]any, 0, len(files))
	for _, f := range files {
		out = append(out, map[string]any{"path": f.Path, "length": f.Length})
	}
	return out
}

// originLabel is the placeholder tracker name of a torrent no tracker indexes.
func originLabel(o p2p.Origin) string {
	switch o {
	case p2p.OriginSpider, p2p.OriginDHT:
		return "dht"
	case p2p.OriginBundle:
		return "bep44"
	default:
		return ""
	}
}

// fallbackSearchName is the first search alias among the candidates.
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

// hashBytes renders info-hashes for a query parameter.
func hashBytes(hashes [][20]byte) [][]byte {
	out := make([][]byte, 0, len(hashes))
	for _, h := range hashes {
		b := make([]byte, 20)
		copy(b, h[:])
		out = append(out, b)
	}
	return out
}
