package pgdb

import (
	"context"
	"errors"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"jacorange/storage"
)

// The parsers and the shared search code were written against a store that
// groups torrents into *buckets* keyed by "searchName:searchOriginal"
// (core.NameToHash). The table keeps that contract on the read and write
// paths: a bucket is the set of rows filed under the key, one row per tracker
// posting (keyed by its topic url), and a bucket write upserts every record
// and drops the rows that left the bucket. That is what lets the parsers and
// search code runs unchanged on top of PostgreSQL.

// OpenRead loads a bucket: every row filed under the key, keyed by the topic
// url the parser that wrote it knows it by.
func (db *DB) OpenRead(key string) (map[string]storage.TorrentDetails, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	rows, err := db.pool.Query(ctx,
		`SELECT `+rowColumns+` FROM torrents WHERE bucket_key = $1 ORDER BY update_time NULLS LAST, url`, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]storage.TorrentDetails{}
	for rows.Next() {
		r, err := scanRow(rows)
		if err != nil {
			return nil, err
		}
		if r.URL == "" {
			continue
		}
		out[r.URL] = r.toMap()
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		// Same contract as the file backend: a bucket that holds nothing does
		// not exist. OpenReadOrEmpty turns this into an empty map.
		return nil, os.ErrNotExist
	}
	return out, nil
}

// OpenReadMany loads every requested bucket in one query. Missing keys are
// simply absent from the result; search treats them as empty. The HTTP
// request's context bounds the query, so a client that disconnects stops a
// large fan-out instead of leaving it running.
func (db *DB) OpenReadMany(ctx context.Context, keys []string) (map[string]map[string]storage.TorrentDetails, error) {
	if len(keys) == 0 {
		return map[string]map[string]storage.TorrentDetails{}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	rows, err := db.pool.Query(ctx,
		`SELECT `+rowColumns+` FROM torrents WHERE bucket_key = ANY($1) ORDER BY update_time NULLS LAST, url`, keys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[string]storage.TorrentDetails{}
	for rows.Next() {
		r, err := scanRow(rows)
		if err != nil {
			return nil, err
		}
		if r.URL == "" || r.BucketKey == "" {
			continue
		}
		bucket := out[r.BucketKey]
		if bucket == nil {
			bucket = map[string]storage.TorrentDetails{}
			out[r.BucketKey] = bucket
		}
		bucket[r.URL] = r.toMap()
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// OpenReadNoCache is identical to OpenRead: PostgreSQL is the source of truth,
// there is no second-level cache to bypass.
func (db *DB) OpenReadNoCache(key string) (map[string]storage.TorrentDetails, error) {
	return db.OpenRead(key)
}

// OpenReadOrEmpty returns an empty bucket instead of an error when the key has
// no rows yet — the shape parsers expect before their first merge.
func (db *DB) OpenReadOrEmpty(key string) (map[string]storage.TorrentDetails, error) {
	bucket, err := db.OpenRead(key)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]storage.TorrentDetails{}, nil
		}
		return nil, err
	}
	if bucket == nil {
		bucket = map[string]storage.TorrentDetails{}
	}
	return bucket, nil
}

// OpenReadOrEmptyLocked reads the bucket and keeps its write lock until the
// returned release func is called — the read-modify-write primitive parsers use
// (merge into the bucket, save, release).
func (db *DB) OpenReadOrEmptyLocked(key string) (map[string]storage.TorrentDetails, func(), error) {
	mu := db.lockKey(key)
	mu.Lock()
	bucket, err := db.OpenReadOrEmpty(key)
	if err != nil {
		mu.Unlock()
		return nil, func() {}, err
	}
	return bucket, mu.Unlock, nil
}

// SaveBucket writes the whole bucket back. storage.UpdateFullDetails runs first
// on every record, exactly as the file backend does, so derived fields
// (quality, videotype, voices, seasons, size, _sn/_so) are computed identically
// on both backends.
//
// Every record is upserted by url — a re-parse of the same topic updates its
// row — and the rows that were in the bucket but are no longer in the map are
// removed.
func (db *DB) SaveBucket(key string, bucket map[string]storage.TorrentDetails, updatedAt time.Time) error {
	if strings.TrimSpace(key) == "" {
		return nil
	}
	for _, t := range bucket {
		storage.UpdateFullDetails(t)
	}
	mu := db.lockKey(key)
	mu.Lock()
	defer mu.Unlock()
	return db.saveBucketLocked(key, bucket, updatedAt)
}

// SaveBucketUnlocked is SaveBucket for callers that already hold the bucket
// lock (see OpenReadOrEmptyLocked).
func (db *DB) SaveBucketUnlocked(key string, bucket map[string]storage.TorrentDetails, updatedAt time.Time) error {
	if strings.TrimSpace(key) == "" {
		return nil
	}
	for _, t := range bucket {
		storage.UpdateFullDetails(t)
	}
	return db.saveBucketLocked(key, bucket, updatedAt)
}

func (db *DB) saveBucketLocked(key string, bucket map[string]storage.TorrentDetails, updatedAt time.Time) error {
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// Deterministic order: the same bucket must produce the same write order
	// run after run, so a failure halfway leaves the same rows behind.
	mapKeys := make([]string, 0, len(bucket))
	for k := range bucket {
		mapKeys = append(mapKeys, k)
	}
	sort.Strings(mapKeys)

	rowsOut := make([]row, 0, len(mapKeys))
	urls := make([]string, 0, len(mapKeys))
	seen := make(map[string]struct{}, len(mapKeys))
	for _, mapKey := range mapKeys {
		t := bucket[mapKey]
		if t == nil {
			continue
		}
		url := strings.TrimSpace(asString(t["url"]))
		if url == "" {
			url = strings.TrimSpace(mapKey)
		}
		if url == "" {
			// Nothing identifies the record: same situation as a tracker page
			// that yielded no magnet, the parser's own counters report it.
			continue
		}
		if _, dup := seen[url]; dup {
			continue
		}
		seen[url] = struct{}{}
		rowsOut = append(rowsOut, rowFromMap(key, url, t, updatedAt))
		urls = append(urls, url)
	}

	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if len(rowsOut) > 0 {
		batch := &pgx.Batch{}
		for _, r := range rowsOut {
			batch.Queue(insertSQL, r.values()...)
		}
		br := tx.SendBatch(ctx, batch)
		for i := 0; i < len(rowsOut); i++ {
			if _, err := br.Exec(); err != nil {
				_ = br.Close()
				return err
			}
		}
		if err := br.Close(); err != nil {
			return err
		}
	}

	// Rows that left the bucket: the parser's map is the whole truth for the
	// key it saves.
	if len(urls) == 0 {
		_, err = tx.Exec(ctx, `DELETE FROM torrents WHERE bucket_key = $1`, key)
	} else {
		_, err = tx.Exec(ctx, `DELETE FROM torrents WHERE bucket_key = $1 AND NOT (url = ANY($2))`, key, urls)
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
func (db *DB) MigrateTorrentToNewKey(t storage.TorrentDetails, newKey string) error {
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

// RemoveKeyFromMasterDb drops a key from the in-memory index. In PostgreSQL the
// index is derived from the table on every refresh, so there is nothing to
// remove: a key has an entry exactly as long as rows carry it, and the table is
// the only source of truth. Like the file backend, this never touches the
// stored records — dropping them is SaveBucket's job.
func (db *DB) RemoveKeyFromMasterDb(key string) {
	db.invalidateMaster()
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
