package pgdb

import (
	"context"
	"errors"
	"log"
	"strings"
	"time"

	"jacorange/filedb"
)

// The function names below mirror filedb.DB so the /dev/* diagnostics endpoints
// work with either backend. Where the file backend inspects a bucket file, the
// PostgreSQL backend asks the same question in SQL.

// SaveChangesToFile is a no-op: in PostgreSQL mode every write is already
// durable, so the periodic masterDb.bz save (and the .gz flush behind it) has
// nothing to do.
func (db *DB) SaveChangesToFile() error { return nil }

// SaveChangesToFileNow is a no-op, see SaveChangesToFile.
func (db *DB) SaveChangesToFileNow() error { return nil }

// FlushDirtyBuckets is a no-op: there are no delayed-write buckets.
func (db *DB) FlushDirtyBuckets() int { return 0 }

// DirtyCount is always 0: writes land in PostgreSQL immediately.
func (db *DB) DirtyCount() int { return 0 }

// EvictCache is a no-op: the only in-memory state is the bucket index, which
// is rebuilt from the table anyway.
func (db *DB) EvictCache(take int) int { return 0 }

// CloseFdbLog is a no-op: the bucket audit log is a file-backend feature.
func (db *DB) CloseFdbLog() {}

// RunBackgroundJobs keeps the in-memory indexes warm. The file backend needs
// this loop to flush dirty buckets and persist masterDb.bz; here the only job
// is refreshing the index caches from the table.
func (db *DB) RunBackgroundJobs(ctx context.Context) {
	db.OrderedMasterEntries()
	log.Printf("pgdb: index cache warm (%d buckets)", len(db.masterEntries()))

	ticker := time.NewTicker(10 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := db.RebuildIndexes(); err != nil {
				log.Printf("pgdb: index refresh failed: %v", err)
			}
		}
	}
}

// SnapshotsForKey returns no candidates: bucket snapshots are a file-backend
// feature. A PostgreSQL deployment takes care of history with pg_dump /
// pg_basebackup instead.
func (db *DB) SnapshotsForKey(key string) []filedb.SnapshotCandidate {
	return []filedb.SnapshotCandidate{}
}

// RestoreBucketFromSnapshot reports that snapshot restore is unavailable in
// PostgreSQL mode.
func (db *DB) RestoreBucketFromSnapshot(key, date string) (filedb.SnapshotCandidate, error) {
	return filedb.SnapshotCandidate{}, errors.New("pgdb: snapshot restore is file-backend only")
}

// UnreadableKeys returns nothing: rows are validated by PostgreSQL, there is no
// bucket file that could be half-written.
func (db *DB) UnreadableKeys() []string { return []string{} }

// RestoreAllUnreadable is a no-op, see UnreadableKeys.
func (db *DB) RestoreAllUnreadable(date string) []filedb.BucketRestoreOutcome {
	return []filedb.BucketRestoreOutcome{}
}

// bucketKeyExpr is the SQL spelling of a bucket key; the diagnostics report it
// under the same "fdbKey" field the file backend uses. In the flat table the
// key is a column of its own.
const bucketKeyExpr = `t.bucket_key`

// primaryURLExpr is the row's own url: every row is one posting, so there is
// nothing to join. Rows the DHT produced carry their magnet instead.
const primaryURLExpr = `t.url`

// nameExpr reads the parsed name out of raw_meta (it has no column of the
// brief's schema).
const nameExpr = `coalesce(t.raw_meta->>'name', '')`

// noTrackerExpr is true when a row claims to come from a tracker but carries no
// tracker name. The DHT spider and the federation legitimately produce such
// rows, so the diagnostics only complain about the ones with origin tracker.
const noTrackerExpr = `coalesce(t.raw_meta->>'origin', 'tracker') = 'tracker' AND btrim(t.tracker) = ''`

// RemoveNullValues scrubs records that carry neither a title nor a name.
// Every other column is NOT NULL in the schema, so there is nothing else to
// clean.
func (db *DB) RemoveNullValues() (int, int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	tag, err := db.pool.Exec(ctx,
		`DELETE FROM torrents t WHERE btrim(t.title) = '' AND btrim(`+nameExpr+`) = ''`)
	if err != nil {
		return 0, 0, err
	}
	if n := tag.RowsAffected(); n > 0 {
		db.invalidateMaster()
		return int(n), 1, nil
	}
	return 0, 0, nil
}

// FindCorrupt reports incomplete records — the SQL counterpart of the file
// backend's bucket scan. The response shape is identical.
func (db *DB) FindCorrupt(sampleSize int) map[string]any {
	if sampleSize <= 0 {
		sampleSize = 20
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	var total int
	_ = db.pool.QueryRow(ctx, `SELECT count(*) FROM torrents`).Scan(&total)

	type section struct {
		count  int
		sample []map[string]any
	}
	sections := map[string]*section{
		"nullValue":           {},
		"missingName":         {},
		"missingOriginalname": {},
		"missingTrackerName":  {},
	}
	where := map[string]string{
		"missingName":         `btrim(` + nameExpr + `) = ''`,
		"missingOriginalname": `btrim(t.original_title) = ''`,
		"missingTrackerName":  noTrackerExpr,
		"nullValue":           `btrim(t.title) = '' OR btrim(t.url) = ''`,
	}
	for name, cond := range where {
		q := `SELECT count(*) FROM torrents t WHERE ` + cond
		_ = db.pool.QueryRow(ctx, q).Scan(&sections[name].count)

		sampleQ := `SELECT ` + bucketKeyExpr + `, ` + primaryURLExpr + `, t.title
		              FROM torrents t
		             WHERE ` + cond + ` LIMIT $1`
		rows, err := db.pool.Query(ctx, sampleQ, sampleSize)
		if err != nil {
			continue
		}
		for rows.Next() {
			var key, url, title string
			if err := rows.Scan(&key, &url, &title); err != nil {
				continue
			}
			sections[name].sample = append(sections[name].sample,
				map[string]any{"fdbKey": key, "url": url, "title": title})
		}
		rows.Close()
	}
	corrupt := map[string]any{
		"unreadableBucket": map[string]any{"count": 0, "sample": []map[string]any{}},
	}
	for name, b := range sections {
		sample := b.sample
		if sample == nil {
			sample = []map[string]any{}
		}
		corrupt[name] = map[string]any{"count": b.count, "sample": sample}
	}
	return map[string]any{
		"ok":            true,
		"totalFdbKeys":  len(db.masterEntries()),
		"totalTorrents": total,
		"corrupt":       corrupt,
	}
}

// FindDuplicateKeys reports buckets whose two aliases (name and original name)
// collapsed into the same search string — the same anomaly the file backend
// looks for in masterDb keys.
func (db *DB) FindDuplicateKeys(tracker string, excludeNumeric bool) map[string]any {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	q := `SELECT ` + bucketKeyExpr + `, count(*)
	        FROM torrents t
	       WHERE split_part(t.bucket_key, ':', 1) = split_part(t.bucket_key, ':', 2)
	         AND split_part(t.bucket_key, ':', 1) <> ''`
	args := []any{}
	if name := strings.TrimSpace(tracker); name != "" {
		q += ` AND t.tracker = $1`
		args = append(args, name)
	}
	if excludeNumeric {
		q += ` AND split_part(t.bucket_key, ':', 1) !~ '^[0-9]+$'`
	}
	q += ` GROUP BY 1 ORDER BY count(*) DESC LIMIT 500`

	rows, err := db.pool.Query(ctx, q, args...)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error(), "count": 0, "keys": []map[string]any{}}
	}
	defer rows.Close()
	keys := []map[string]any{}
	for rows.Next() {
		var key string
		var count int
		if err := rows.Scan(&key, &count); err != nil {
			continue
		}
		keys = append(keys, map[string]any{"key": key, "count": count})
	}
	return map[string]any{"ok": true, "count": len(keys), "keys": keys}
}

// FindEmptySearchFields reports records whose search aliases are empty. They
// are columns now (search_name / search_orig_name), which makes the check an
// index scan instead of a JSON walk over every row.
func (db *DB) FindEmptySearchFields(sampleSize int) map[string]any {
	if sampleSize <= 0 {
		sampleSize = 20
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	var total int
	_ = db.pool.QueryRow(ctx, `SELECT count(*) FROM torrents`).Scan(&total)

	count := func(q string) int {
		var n int
		_ = db.pool.QueryRow(ctx, q).Scan(&n)
		return n
	}
	const snExpr = `coalesce(btrim(split_part(t.bucket_key, ':', 1)), '')`
	const soExpr = `coalesce(btrim(split_part(t.bucket_key, ':', 2)), '')`
	emptySn := count(`SELECT count(*) FROM torrents t WHERE ` + snExpr + ` = ''`)
	emptySo := count(`SELECT count(*) FROM torrents t WHERE ` + soExpr + ` = ''`)
	emptyBoth := count(`SELECT count(*) FROM torrents t WHERE ` + snExpr + ` = '' AND ` + soExpr + ` = ''`)

	sample := func(cond string) []map[string]any {
		out := []map[string]any{}
		q := `SELECT ` + bucketKeyExpr + `, ` + primaryURLExpr + `, t.title, ` + nameExpr + `, t.original_title
		        FROM torrents t
		       WHERE ` + cond + ` LIMIT $1`
		rows, err := db.pool.Query(ctx, q, sampleSize)
		if err != nil {
			return out
		}
		defer rows.Close()
		for rows.Next() {
			var key, url, title, name, original string
			if err := rows.Scan(&key, &url, &title, &name, &original); err != nil {
				continue
			}
			out = append(out, map[string]any{
				"fdbKey": key, "url": url, "title": title, "name": name, "originalname": original,
			})
		}
		return out
	}
	return map[string]any{
		"ok":            true,
		"totalFdbKeys":  len(db.masterEntries()),
		"totalTorrents": total,
		"emptySearchFields": map[string]any{
			"emptySn":   map[string]any{"count": emptySn, "sample": sample(snExpr + ` = ''`)},
			"emptySo":   map[string]any{"count": emptySo, "sample": sample(soExpr + ` = ''`)},
			"emptyBoth": map[string]any{"count": emptyBoth, "sample": sample(snExpr + ` = '' AND ` + soExpr + ` = ''`)},
			"total":     emptySn + emptySo + emptyBoth,
		},
	}
}
