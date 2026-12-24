package pgdb

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"jacred/filedb"
)

// OpenRead loads a bucket — every torrent sharing the key — as the same
// url→record map the file backend returns.
func (db *DB) OpenRead(key string) (map[string]filedb.TorrentDetails, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	rows, err := db.pool.Query(ctx, `SELECT `+rowColumns+` FROM torrents WHERE bucket_key = $1`, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]filedb.TorrentDetails{}
	for rows.Next() {
		var r torrentRow
		if err := rows.Scan(r.scanTargets()...); err != nil {
			return nil, err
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

// SaveBucket writes the whole bucket back. filedb.UpdateFullDetails runs first
// on every record, exactly as the file backend does, so derived fields
// (quality, videotype, voices, languages, seasons, size, _sn/_so) are computed
// identically on both backends.
//
// The write is one transaction: upsert every record (ON CONFLICT (url)) and
// delete the rows of the bucket that are no longer present. That is the
// dedup/merge rule of the bucket model: one row per URL, latest record wins,
// and a record that moved to another bucket key leaves this one.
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
	searchName, searchOrig := bucketKeyParts(key)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	urls := make([]string, 0, len(bucket))
	batch := &pgx.Batch{}
	for url, t := range bucket {
		if t == nil || strings.TrimSpace(url) == "" {
			continue
		}
		urls = append(urls, url)
		batch.Queue(insertSQL, rowValues(key, searchName, searchOrig, url, t, updatedAt)...)
	}
	if batch.Len() > 0 {
		br := tx.SendBatch(ctx, batch)
		for i := 0; i < batch.Len(); i++ {
			if _, err := br.Exec(); err != nil {
				_ = br.Close()
				return err
			}
		}
		if err := br.Close(); err != nil {
			return err
		}
	}
	if len(urls) == 0 {
		if _, err := tx.Exec(ctx, `DELETE FROM torrents WHERE bucket_key = $1`, key); err != nil {
			return err
		}
	} else {
		if _, err := tx.Exec(ctx,
			`DELETE FROM torrents WHERE bucket_key = $1 AND NOT (url = ANY($2))`, key, urls); err != nil {
			return err
		}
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
	url := valueString(t["url"])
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
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := db.pool.Exec(ctx, `DELETE FROM torrents WHERE bucket_key = $1`, key); err == nil {
		db.invalidateMaster()
	}
}
