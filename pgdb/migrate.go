package pgdb

import (
	"context"
	"log"
	"strings"
)

// schemaSQL creates the torrents table. Every field a TorrentDetails map can
// carry is either a column (the ones searches, dedup and stats need) or lives
// in raw_meta (JSONB) — so a record round-trips through the database without
// losing a single key.
const schemaSQL = `
CREATE TABLE IF NOT EXISTS torrents (
    id             text        PRIMARY KEY,
    bucket_key     text        NOT NULL,
    tracker        text        NOT NULL DEFAULT '',
    url            text        NOT NULL UNIQUE,
    title          text        NOT NULL DEFAULT '',
    name           text        NOT NULL DEFAULT '',
    original_title text        NOT NULL DEFAULT '',
    relased        integer     NOT NULL DEFAULT 0,
    size           bigint      NOT NULL DEFAULT 0,
    size_name      text        NOT NULL DEFAULT '',
    create_time    timestamptz,
    update_time    timestamptz,
    sid            integer     NOT NULL DEFAULT 0,
    pir            integer     NOT NULL DEFAULT 0,
    magnet         text        NOT NULL DEFAULT '',
    videotype      text        NOT NULL DEFAULT '',
    quality        integer     NOT NULL DEFAULT 0,
    voices         text[]      NOT NULL DEFAULT '{}',
    seasons        integer[]   NOT NULL DEFAULT '{}',
    languages      text[]      NOT NULL DEFAULT '{}',
    kp_id          text        NOT NULL DEFAULT '',
    imdb_id        text        NOT NULL DEFAULT '',
    types          text[]      NOT NULL DEFAULT '{}',
    search_name    text        NOT NULL DEFAULT '',
    search_orig    text        NOT NULL DEFAULT '',
    raw_meta       jsonb       NOT NULL DEFAULT '{}'::jsonb
)`

// btreeIdxSQL holds the indexes that only need core PostgreSQL.
const btreeIdxSQL = `
CREATE INDEX IF NOT EXISTS torrents_bucket_key_idx ON torrents (bucket_key);
CREATE INDEX IF NOT EXISTS torrents_search_name_idx ON torrents (search_name);
CREATE INDEX IF NOT EXISTS torrents_search_orig_idx ON torrents (search_orig);
CREATE INDEX IF NOT EXISTS torrents_kp_id_idx ON torrents (kp_id);
CREATE INDEX IF NOT EXISTS torrents_imdb_id_idx ON torrents (imdb_id);
CREATE INDEX IF NOT EXISTS torrents_tracker_idx ON torrents (tracker);
CREATE INDEX IF NOT EXISTS torrents_update_time_idx ON torrents (update_time)`

// trgmIdxSQL holds the fuzzy-search indexes. They need pg_trgm, so they are
// applied separately and a failure is a warning rather than a fatal error —
// the store stays fully functional with btree indexes alone, just slower on
// substring searches.
const trgmIdxSQL = `
CREATE INDEX IF NOT EXISTS torrents_title_trgm_idx ON torrents USING gin (title gin_trgm_ops);
CREATE INDEX IF NOT EXISTS torrents_original_title_trgm_idx ON torrents USING gin (original_title gin_trgm_ops);
CREATE INDEX IF NOT EXISTS torrents_name_trgm_idx ON torrents USING gin (name gin_trgm_ops);
CREATE INDEX IF NOT EXISTS torrents_search_name_trgm_idx ON torrents USING gin (search_name gin_trgm_ops);
CREATE INDEX IF NOT EXISTS torrents_search_orig_trgm_idx ON torrents USING gin (search_orig gin_trgm_ops)`

// migrate applies the schema. Idempotent: every statement is IF NOT EXISTS, so
// it runs on every start.
func (db *DB) migrate(ctx context.Context) error {
	trgm := true
	if _, err := db.pool.Exec(ctx, `CREATE EXTENSION IF NOT EXISTS pg_trgm`); err != nil {
		trgm = false
		log.Printf("pgdb: warning: could not enable pg_trgm (%v) — fuzzy (GIN) indexes will be skipped", err)
	}
	for _, stmt := range splitStatements(schemaSQL) {
		if _, err := db.pool.Exec(ctx, stmt); err != nil {
			return err
		}
	}
	for _, stmt := range splitStatements(btreeIdxSQL) {
		if _, err := db.pool.Exec(ctx, stmt); err != nil {
			return err
		}
	}
	if trgm {
		for _, stmt := range splitStatements(trgmIdxSQL) {
			if _, err := db.pool.Exec(ctx, stmt); err != nil {
				log.Printf("pgdb: warning: %v", err)
			}
		}
	}
	return nil
}

func splitStatements(sql string) []string {
	parts := strings.Split(sql, ";")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}
