package pgdb

import (
	"context"
	"errors"
	"os"
	"sort"
	"strings"
	"time"

	"jacorange/filedb"
	"jacorange/internal/p2p"
)

// The parsers and the shared search code were written against a store that
// groups torrents into *buckets* keyed by "searchName:searchOriginal"
// (core.NameToHash). In PostgreSQL the primary key is the info-hash, but the
// bucket contract is kept on the read and write paths: a bucket read returns
// the torrents filed under that alias pair, one record per tracker url, and a
// bucket write upserts every record and drops the rows that left the bucket.
// That is what lets the parsers and filedb's search code run unchanged.

// OpenRead loads a bucket: every torrent filed under the key, one record per
// tracker that carries it, keyed by that tracker's topic url.
func (db *DB) OpenRead(key string) (map[string]filedb.TorrentDetails, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	sn, so := bucketKeyParts(key)
	recs, err := db.recordsByAlias(ctx, sn, so)
	if err != nil {
		return nil, err
	}
	if len(recs) == 0 {
		// Same contract as the file backend: a bucket that holds nothing does
		// not exist. OpenReadOrEmpty turns this into an empty map.
		return nil, os.ErrNotExist
	}
	hashes := make([][20]byte, 0, len(recs))
	for _, rec := range recs {
		hashes = append(hashes, rec.Btih)
	}
	sources, err := db.loadSources(ctx, hashes)
	if err != nil {
		return nil, err
	}
	peers := db.peerPoints()
	out := make(map[string]filedb.TorrentDetails, len(recs))
	for _, rec := range recs {
		list := sources[rec.Btih]
		if len(list) == 0 {
			// A torrent no tracker indexes: the magnet stands in for the topic
			// url as the bucket key, since it is unique and it is what a client
			// would use anyway.
			url := syntheticURL(rec)
			t := detailsFromRecord(rec, nil, peers)
			t["url"] = url
			out[url] = t
			continue
		}
		for i := range list {
			src := list[i]
			if src.topicURL == "" {
				continue
			}
			out[src.topicURL] = detailsFromRecord(rec, &src, peers)
		}
	}
	return out, nil
}

// OpenReadNoCache is identical to OpenRead: PostgreSQL is the source of truth,
// there is no second-level cache to bypass.
func (db *DB) OpenReadNoCache(key string) (map[string]filedb.TorrentDetails, error) {
	return db.OpenRead(key)
}

// OpenReadOrEmpty returns an empty bucket instead of an error when the key has
// no rows yet — the shape parsers expect before their first merge.
func (db *DB) OpenReadOrEmpty(key string) (map[string]filedb.TorrentDetails, error) {
	bucket, err := db.OpenRead(key)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]filedb.TorrentDetails{}, nil
		}
		return nil, err
	}
	if bucket == nil {
		bucket = map[string]filedb.TorrentDetails{}
	}
	return bucket, nil
}

// OpenReadOrEmptyLocked reads the bucket and keeps its write lock until the
// returned release func is called — the read-modify-write primitive parsers use
// (merge into the bucket, save, release).
func (db *DB) OpenReadOrEmptyLocked(key string) (map[string]filedb.TorrentDetails, func(), error) {
	mu := db.lockKey(key)
	mu.Lock()
	bucket, err := db.OpenReadOrEmpty(key)
	if err != nil {
		mu.Unlock()
		return nil, func() {}, err
	}
	return bucket, mu.Unlock, nil
}

// recordsByAlias returns the torrents filed under a search-alias pair.
func (db *DB) recordsByAlias(ctx context.Context, sn, so string) ([]p2p.Record, error) {
	rows, err := db.pool.Query(ctx,
		`SELECT `+torrentColumns+` FROM jacorange_torrents
		  WHERE search_name = $1 AND search_orig_name = $2
		  ORDER BY created_at, btih`, sn, so)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []p2p.Record
	for rows.Next() {
		rec, err := scanRecord(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// loadSources returns the trackers that carry each torrent. The order is
// deterministic (a topic url first, then by tracker name) because the read path
// hands the rows out in that order.
func (db *DB) loadSources(ctx context.Context, hashes [][20]byte) (map[[20]byte][]sourceRow, error) {
	out := map[[20]byte][]sourceRow{}
	if len(hashes) == 0 {
		return out, nil
	}
	raw := hashBytes(hashes)
	rows, err := db.pool.Query(ctx, `
		SELECT btih, tracker, topic_url, magnet, seeders, leechers, extra
		  FROM jacorange_torrent_sources
		 WHERE btih = ANY($1)
		 ORDER BY (topic_url <> '') DESC, tracker`, raw)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			btih  []byte
			src   sourceRow
			extra []byte
		)
		if err := rows.Scan(&btih, &src.tracker, &src.topicURL, &src.magnet,
			&src.seeders, &src.leechers, &extra); err != nil {
			return nil, err
		}
		if len(btih) != 20 {
			continue
		}
		var h [20]byte
		copy(h[:], btih)
		out[h] = append(out[h], src)
	}
	return out, rows.Err()
}

// SaveBucket writes the whole bucket back. filedb.UpdateFullDetails runs first
// on every record, exactly as the file backend does, so derived fields
// (quality, videotype, voices, languages, seasons, size, _sn/_so) are computed
// identically on both backends.
//
// Every record is upserted by info-hash — that is the dedup rule: two topic
// urls carrying the same torrent become one row with two sources — and the rows
// that were in the bucket but are no longer in the map are removed.
func (db *DB) SaveBucket(key string, bucket map[string]filedb.TorrentDetails, updatedAt time.Time) error {
	if strings.TrimSpace(key) == "" {
		return nil
	}
	for _, t := range bucket {
		filedb.UpdateFullDetails(t)
	}
	mu := db.lockKey(key)
	mu.Lock()
	defer mu.Unlock()
	return db.saveBucketLocked(key, bucket, updatedAt)
}

// SaveBucketUnlocked is SaveBucket for callers that already hold the bucket
// lock (see OpenReadOrEmptyLocked).
func (db *DB) SaveBucketUnlocked(key string, bucket map[string]filedb.TorrentDetails, updatedAt time.Time) error {
	if strings.TrimSpace(key) == "" {
		return nil
	}
	for _, t := range bucket {
		filedb.UpdateFullDetails(t)
	}
	return db.saveBucketLocked(key, bucket, updatedAt)
}

func (db *DB) saveBucketLocked(key string, bucket map[string]filedb.TorrentDetails, updatedAt time.Time) error {
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}
	sn, so := bucketKeyParts(key)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// Deterministic order: the same bucket must produce the same write order
	// run after run, so a failure halfway leaves the same rows behind.
	keys := make([]string, 0, len(bucket))
	for k := range bucket {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	recs := make([]p2p.Record, 0, len(keys))
	sources := make([][]sourceRow, 0, len(keys))
	saved := make([][20]byte, 0, len(keys))
	type owner struct {
		btih    [20]byte
		url     string
		tracker string
	}
	var owners []owner
	for _, mapKey := range keys {
		t := bucket[mapKey]
		if t == nil {
			continue
		}
		url := strings.TrimSpace(asString(t["url"]))
		if url == "" {
			url = strings.TrimSpace(mapKey)
		}
		rec, srcs, err := recordFromDetails(url, t, updatedAt)
		if err != nil {
			// A record without an info-hash has nothing to be keyed on. It is
			// the same situation as a tracker page that yielded no magnet; the
			// parser's own counters report it.
			continue
		}
		// The bucket aliases are what OpenRead(key) looks rows up by, so the
		// row is filed under the key the caller saved it with.
		rec.SearchName, rec.SearchOrigName = sn, so
		recs = append(recs, rec)
		sources = append(sources, srcs)
		saved = append(saved, rec.Btih)
		for _, src := range srcs {
			if src.tracker != "" && src.topicURL != "" {
				owners = append(owners, owner{btih: rec.Btih, url: src.topicURL, tracker: src.tracker})
			}
		}
	}

	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockHashes(ctx, tx, saved); err != nil {
		return err
	}
	if _, err := db.upsertRecordsTx(ctx, tx, recs, sources); err != nil {
		return err
	}
	// A topic url belongs to exactly one tracker. When a record's tracker name
	// is corrected, the old source row would otherwise linger next to the new
	// one and OpenRead would hand out the same url twice.
	for _, o := range owners {
		if _, err := tx.Exec(ctx, `
			DELETE FROM jacorange_torrent_sources
			 WHERE btih = $1 AND topic_url = $2 AND tracker <> $3`,
			o.btih[:], o.url, o.tracker); err != nil {
			return err
		}
	}
	// Rows that left the bucket: the parser's map is the whole truth for the
	// key it saves.
	if len(saved) == 0 {
		_, err = tx.Exec(ctx,
			`DELETE FROM jacorange_torrents WHERE search_name = $1 AND search_orig_name = $2`, sn, so)
	} else {
		_, err = tx.Exec(ctx, `DELETE FROM jacorange_torrents
		                        WHERE search_name = $1 AND search_orig_name = $2
		                          AND NOT (btih = ANY($3))`, sn, so, hashBytes(saved))
	}
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	db.invalidateMaster()
	return nil
}

// MigrateTorrentToNewKey moves one record to another bucket (the file backend
// does the same when a title's search name is corrected).
func (db *DB) MigrateTorrentToNewKey(t filedb.TorrentDetails, newKey string) error {
	if newKey == "" || !strings.Contains(newKey, ":") {
		return nil
	}
	url := strings.TrimSpace(asString(t["url"]))
	if url == "" {
		return nil
	}
	mu := db.lockKey(newKey)
	mu.Lock()
	defer mu.Unlock()
	bucket, err := db.OpenReadOrEmpty(newKey)
	if err != nil {
		return err
	}
	bucket[url] = t
	when, ok := parseTimeValue(t["updateTime"])
	if !ok {
		when = time.Now().UTC()
	}
	return db.saveBucketLocked(newKey, bucket, when)
}

// RemoveKeyFromMasterDb drops a bucket from the index. In PostgreSQL the index
// is derived from the table, so the bucket's rows are removed with it.
func (db *DB) RemoveKeyFromMasterDb(key string) {
	sn, so := bucketKeyParts(key)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := db.pool.Exec(ctx,
		`DELETE FROM jacorange_torrents WHERE search_name = $1 AND search_orig_name = $2`, sn, so); err == nil {
		db.invalidateMaster()
	}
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

// peerPoints is this node's own peer address as it appears in a magnet's x.pe
// parameter. The live P2P node's view wins: it is what the DHT sees and what a
// client can actually dial. The configured external_addr is the fallback for a
// node that has not learned its address yet.
func (db *DB) peerPoints() []string {
	db.peerHintMu.RLock()
	hint := db.peerHint
	db.peerHintMu.RUnlock()
	if hint != nil {
		if addr := strings.TrimSpace(hint()); addr != "" {
			return []string{addr}
		}
	}
	addr := strings.TrimSpace(db.GetConfig().P2P.ExternalAddr)
	if addr == "" {
		return nil
	}
	return []string{addr}
}
