package pgdb

import (
	"context"
	"fmt"
	"strings"
	"time"

	"jacorange/filedb"
)

var _ filedb.StatsSource = (*DB)(nil)

// StorageStats answers the database card of the stats page straight from the
// PostgreSQL catalogues: nothing is estimated, nothing is derived from what
// this process happens to hold in memory, so the numbers stay right when a
// second jacorange, a psql session or a migration wrote to the same database.
//
// The queries are cheap but not free — count(*) over 400k rows and a GROUP BY
// tracker are two sequential scans — so the caller is expected to cache the
// result; handleStatsDB does, for a minute.
func (db *DB) StorageStats(ctx context.Context) (filedb.StorageStats, error) {
	out := filedb.StorageStats{Backend: "postgresql", CollectedAt: time.Now().UTC().Format(time.RFC3339)}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	if err := db.pool.QueryRow(ctx, `SELECT current_setting('server_version'), current_database(), pg_database_size(current_database())`).
		Scan(&out.Version, &out.Database, &out.Bytes); err != nil {
		return filedb.StorageStats{}, fmt.Errorf("pgdb: stats: database size: %w", err)
	}

	// Per-relation sizes come from the catalogues, so they cost nothing; the
	// row counts are exact count(*). pg_total_relation_size covers the heap,
	// the TOAST table and the indexes, so total is not table + index: a jsonb
	// column lives out of line and the difference is real.
	rows, err := db.pool.Query(ctx, `
		SELECT c.relname,
		       pg_relation_size(c.oid),
		       pg_indexes_size(c.oid),
		       pg_total_relation_size(c.oid)
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = current_schema() AND c.relkind = 'r'
		ORDER BY pg_total_relation_size(c.oid) DESC`)
	if err != nil {
		return filedb.StorageStats{}, fmt.Errorf("pgdb: stats: relation sizes: %w", err)
	}
	tables := make([]filedb.StorageTable, 0, 4)
	for rows.Next() {
		var t filedb.StorageTable
		if err := rows.Scan(&t.Name, &t.TableBytes, &t.IndexBytes, &t.Bytes); err != nil {
			rows.Close()
			return filedb.StorageStats{}, fmt.Errorf("pgdb: stats: relation sizes: %w", err)
		}
		tables = append(tables, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return filedb.StorageStats{}, fmt.Errorf("pgdb: stats: relation sizes: %w", err)
	}

	// Exact counts for the tables we own. A relation that is not there (a
	// database that has not run the p2p migration yet, say) counts as zero
	// instead of failing the whole card.
	for i := range tables {
		n, err := db.countRows(ctx, tables[i].Name)
		if err != nil {
			return filedb.StorageStats{}, err
		}
		tables[i].Rows = n
		if tables[i].Name == "torrents" {
			out.Torrents = n
		}
	}
	out.Tables = tables
	for _, t := range tables {
		out.TableBytes += t.TableBytes
		out.IndexBytes += t.IndexBytes
	}

	// Sources: how many distinct torrents (info-hashes) the rows describe. The
	// flat table has no separate source table — every row is one posting.
	if err := db.pool.QueryRow(ctx,
		`SELECT count(DISTINCT btih) FROM torrents WHERE btih IS NOT NULL`).Scan(&out.Sources); err != nil {
		return filedb.StorageStats{}, fmt.Errorf("pgdb: stats: sources: %w", err)
	}

	var oldest, newest *time.Time
	if err := db.pool.QueryRow(ctx, `SELECT min(create_time), max(update_time) FROM torrents`).
		Scan(&oldest, &newest); err != nil {
		return filedb.StorageStats{}, fmt.Errorf("pgdb: stats: freshness: %w", err)
	}
	if newest != nil {
		out.Newest = newest.UTC().Format(time.RFC3339)
	}
	if oldest != nil {
		out.Oldest = oldest.UTC().Format(time.RFC3339)
	}

	// How many releases each tracker contributed. A release carried by two
	// trackers counts under both, which is what the tracker list is for.
	trows, err := db.pool.Query(ctx, `
		SELECT tracker, count(*) FROM torrents
		 WHERE tracker <> ''
		 GROUP BY tracker ORDER BY count(*) DESC, tracker`)
	if err != nil {
		return filedb.StorageStats{}, fmt.Errorf("pgdb: stats: trackers: %w", err)
	}
	defer trows.Close()
	for trows.Next() {
		var t filedb.StorageTracker
		if err := trows.Scan(&t.Tracker, &t.Torrents); err != nil {
			return filedb.StorageStats{}, fmt.Errorf("pgdb: stats: trackers: %w", err)
		}
		out.Trackers = append(out.Trackers, t)
	}
	if err := trows.Err(); err != nil {
		return filedb.StorageStats{}, fmt.Errorf("pgdb: stats: trackers: %w", err)
	}
	return out, nil
}

// countRows is count(*) for a relation whose name came from pg_class, so the
// identifier is quoted rather than passed as a parameter (names cannot be
// parameters) — %I would need a round trip, pgx.Identifier does it locally.
func (db *DB) countRows(ctx context.Context, table string) (int64, error) {
	if strings.ContainsAny(table, `"`+"'") {
		return 0, fmt.Errorf("pgdb: stats: bad relation name %q", table)
	}
	var n int64
	q := `SELECT count(*) FROM "` + table + `"`
	if err := db.pool.QueryRow(ctx, q).Scan(&n); err != nil {
		return 0, fmt.Errorf("pgdb: stats: count %s: %w", table, err)
	}
	return n, nil
}
