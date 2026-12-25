package pgdb

import (
	"context"
	"log"
	"strings"
	"time"
)

// The schema is the one the project brief asks for, column for column: a flat
// `torrents` table where a row is one tracker's posting of a release. Identity
// is the posting (`id` = md5 of the topic url, `url` UNIQUE), a duplicate of
// the same posting is merged by ON CONFLICT (url), and the same release coming
// from two trackers is two rows that the shared storage merge folds on the way
// out — exactly the model the bucket files had, so nothing in the search code,
// the parsers or the API has to know which backend is configured.
//
// Three columns exist on top of the brief, because the engine needs them and
// they cannot live in the record itself:
//
//   - bucket_key — "searchName:searchOriginal" (core.NameToHash), the key the
//     parsers file a release under and the search walks by;
//   - btih       — info-hash decoded from the magnet, the key of the P2P
//     subsystem (DHT spider, BEP 44 federation); a record without a magnet has
//     it NULL;
//   - seq_id     — publication cursor of the federation: it only moves when a
//     row's content actually changed.
const schemaSQL = `
CREATE TABLE IF NOT EXISTS torrents (
    id             text        PRIMARY KEY,
    tracker        text        NOT NULL DEFAULT '',
    url            text        NOT NULL UNIQUE,
    title          text        NOT NULL DEFAULT '',
    original_title text        NOT NULL DEFAULT '',
    relased        integer     NOT NULL DEFAULT 0,
    size           bigint      NOT NULL DEFAULT 0,
    create_time    timestamptz,
    update_time    timestamptz,
    sid            integer     NOT NULL DEFAULT 0,
    pir            integer     NOT NULL DEFAULT 0,
    magnet         text        NOT NULL DEFAULT '',
    videotype      text        NOT NULL DEFAULT '',
    quality        integer     NOT NULL DEFAULT 0,
    voices         text[]      NOT NULL DEFAULT '{}',
    seasons        integer[]   NOT NULL DEFAULT '{}',
    kp_id          text        NOT NULL DEFAULT '',
    imdb_id        text        NOT NULL DEFAULT '',
    types          text[]      NOT NULL DEFAULT '{}',
    raw_meta       jsonb       NOT NULL DEFAULT '{}'::jsonb,
    bucket_key     text        NOT NULL DEFAULT '',
    btih           bytea,
    seq_id         bigserial   NOT NULL
);

CREATE TABLE IF NOT EXISTS p2p_peers (
    public_key  bytea       PRIMARY KEY,
    addr        text        NOT NULL DEFAULT '',
    name        text        NOT NULL DEFAULT '',
    seq         bigint      NOT NULL DEFAULT 0,
    last_seen   timestamptz NOT NULL DEFAULT now(),
    valid_until timestamptz NOT NULL DEFAULT now(),
    active      boolean     NOT NULL DEFAULT true,
    trust_level integer     NOT NULL DEFAULT 1
)`

// btreeIdxSQL holds the plain indexes: the four the brief names
// (kp_id, imdb_id, tracker, update_time) plus the ones the engine's own
// access paths need.
const btreeIdxSQL = `
CREATE INDEX IF NOT EXISTS torrents_kp_id_idx ON torrents (kp_id);
CREATE INDEX IF NOT EXISTS torrents_imdb_id_idx ON torrents (imdb_id);
CREATE INDEX IF NOT EXISTS torrents_tracker_idx ON torrents (tracker);
CREATE INDEX IF NOT EXISTS torrents_update_time_idx ON torrents (update_time);
CREATE INDEX IF NOT EXISTS torrents_bucket_key_idx ON torrents (bucket_key);
CREATE INDEX IF NOT EXISTS torrents_btih_idx ON torrents (btih);
CREATE INDEX IF NOT EXISTS torrents_seq_id_idx ON torrents (seq_id);
CREATE INDEX IF NOT EXISTS p2p_peers_valid_until_idx ON p2p_peers (valid_until)`

// trgmIdxSQL holds the fuzzy-search indexes the brief asks for: pg_trgm GIN
// over title and original_title. bucket_key gets one as well — MatchingKeys
// asks it with LIKE patterns, and that is the query a client actually waits
// on.
const trgmIdxSQL = `
CREATE INDEX IF NOT EXISTS torrents_title_trgm_idx ON torrents USING gin (title gin_trgm_ops);
CREATE INDEX IF NOT EXISTS torrents_original_title_trgm_idx ON torrents USING gin (original_title gin_trgm_ops);
CREATE INDEX IF NOT EXISTS torrents_bucket_key_trgm_idx ON torrents USING gin (bucket_key gin_trgm_ops)`

// ddlTimeout bounds the schema part of migrate: creating tables and indexes is
// fast, and a slow one means the database is in trouble.
const ddlTimeout = 60 * time.Second

// legacyTimeout covers the one-off conversion of the info-hash schema. It
// walks the whole store, so it gets the budget of a data migration rather than
// the budget of a DDL statement.
const legacyTimeout = 30 * time.Minute

// migrate applies the schema. Idempotent: every statement is IF NOT EXISTS, so
// it runs on every start. A database created by the info-hash schema
// (jacorange_torrents + jacorange_torrent_sources) is converted into the flat
// table first, then the old tables are dropped.
func (db *DB) migrate(ctx context.Context) error {
	trgm := true
	if _, err := db.pool.Exec(ctx, `CREATE EXTENSION IF NOT EXISTS pg_trgm`); err != nil {
		trgm = false
		log.Printf("pgdb: warning: could not enable pg_trgm (%v) — fuzzy (GIN) indexes will be skipped", err)
	}

	// The peer table is renamed before the schema is applied: CREATE TABLE IF
	// NOT EXISTS p2p_peers would otherwise shadow the legacy table and the
	// rename would look like "both exist" and drop the rows.
	ddlCtx, cancel := context.WithTimeout(ctx, ddlTimeout)
	if err := db.renameLegacyPeers(ddlCtx); err != nil {
		cancel()
		return err
	}
	for _, stmt := range splitStatements(schemaSQL) {
		if _, err := db.pool.Exec(ddlCtx, stmt); err != nil {
			cancel()
			return err
		}
	}
	cancel()

	// The conversion runs before the indexes: inserting into a table that has
	// only its primary key is far cheaper than maintaining five of them.
	convCtx, convCancel := context.WithTimeout(ctx, legacyTimeout)
	if err := db.convertLegacySchema(convCtx); err != nil {
		convCancel()
		return err
	}
	convCancel()

	ddlCtx, cancel = context.WithTimeout(ctx, ddlTimeout)
	defer cancel()
	for _, stmt := range splitStatements(btreeIdxSQL) {
		if _, err := db.pool.Exec(ddlCtx, stmt); err != nil {
			return err
		}
	}
	if trgm {
		for _, stmt := range splitStatements(trgmIdxSQL) {
			if _, err := db.pool.Exec(ddlCtx, stmt); err != nil {
				log.Printf("pgdb: warning: %v", err)
			}
		}
	}
	return nil
}

// renameLegacyPeers moves the federation peer table to its unprefixed name.
// The prefix was a leftover of the dbper-table era; the database is ours, the
// table name does not need a namespace.
func (db *DB) renameLegacyPeers(ctx context.Context) error {
	var legacy, current bool
	if err := db.pool.QueryRow(ctx,
		`SELECT to_regclass('jacorange_p2p_peers') IS NOT NULL, to_regclass('p2p_peers') IS NOT NULL`).
		Scan(&legacy, &current); err != nil {
		return err
	}
	if !legacy {
		return nil
	}
	if current {
		// Both exist: the new table is the live one, the old is a leftover.
		_, err := db.pool.Exec(ctx, `DROP TABLE jacorange_p2p_peers`)
		return err
	}
	if _, err := db.pool.Exec(ctx, `ALTER TABLE jacorange_p2p_peers RENAME TO p2p_peers`); err != nil {
		return err
	}
	// The table's indexes keep the old prefix through a rename; the primary
	// key is renamed to match, and the secondary index is simply dropped —
	// btreeIdxSQL recreates it under the new name, and this way the two
	// spellings can never end up side by side.
	if _, err := db.pool.Exec(ctx, `ALTER INDEX jacorange_p2p_peers_pkey RENAME TO p2p_peers_pkey`); err != nil {
		log.Printf("pgdb: warning: renaming the peers primary key: %v", err)
	}
	if _, err := db.pool.Exec(ctx, `DROP INDEX IF EXISTS jacorange_p2p_peers_valid_until_idx`); err != nil {
		return err
	}
	return nil
}

// convertLegacySchema rewrites the info-hash schema into the flat table.
//
// One old row is a release with N sources (one per tracker that carried it).
// The flat table wants one row per source, so the join below fans out: the
// topic url becomes `id` and `url`, the source's magnet and seeder counts
// become the row's, the release's own fields are copied over and whatever has
// no column (parsed name, languages, announce list, files, is_private, the
// aliases) travels in raw_meta. A release no tracker carried (DHT spider,
// federation) still becomes one row, with its magnet standing in for the url.
//
// The sequence is moved past the highest converted seq_id so the federation
// cursor keeps walking forward from where the old schema left it.
func (db *DB) convertLegacySchema(ctx context.Context) error {
	var legacy, current bool
	if err := db.pool.QueryRow(ctx,
		`SELECT to_regclass('jacorange_torrents') IS NOT NULL, to_regclass('jacorange_torrent_sources') IS NOT NULL`).
		Scan(&legacy, &current); err != nil {
		return err
	}
	if !legacy || !current {
		return nil
	}
	log.Printf("pgdb: converting jacorange_torrents/jacorange_torrent_sources into torrents")

	const metaExpr = `jsonb_strip_nulls(t.raw_meta || jsonb_build_object(
		'name',       t.name,
		'sizeName',   t.size_name,
		'languages',  to_jsonb(t.languages),
		'trackers',   to_jsonb(t.trackers),
		'files',      t.files,
		'is_private', t.is_private,
		'origin',     t.origin))`

	const header = `INSERT INTO torrents (id, tracker, url, title, original_title, relased, size,
		create_time, update_time, sid, pir, magnet, videotype, quality, voices, seasons,
		kp_id, imdb_id, types, raw_meta, bucket_key, btih, seq_id) `

	// 1. One row per tracker source, keyed by the topic url.
	fromSources := header + `
	SELECT md5(s.topic_url), s.tracker, s.topic_url, t.title, t.original_name, t.release_year,
	       t.size_bytes, t.created_at, t.updated_at, s.seeders, s.leechers,
	       CASE WHEN s.magnet <> '' THEN s.magnet
	            ELSE 'magnet:?xt=urn:btih:' || encode(t.btih, 'hex') END,
	       t.video_type, t.quality, t.voices, t.seasons, t.kp_id, t.imdb_id, t.types,
	       ` + metaExpr + `,
	       t.search_name || ':' || t.search_orig_name, t.btih, t.seq_id
	  FROM jacorange_torrents t
	  JOIN jacorange_torrent_sources s ON s.btih = t.btih
	 WHERE s.topic_url <> ''
	ON CONFLICT (url) DO NOTHING`

	// 2. Releases no tracker carried: the built magnet is the identity.
	fromOrphans := header + `
	SELECT md5(o.magnet), '', o.magnet, o.title, o.original_name, o.release_year,
	       o.size_bytes, o.created_at, o.updated_at, o.seeders, o.leechers,
	       o.magnet, o.video_type, o.quality, o.voices, o.seasons, o.kp_id, o.imdb_id, o.types,
	       o.meta, o.bucket_key, o.btih, o.seq_id
	  FROM (
	        SELECT t.*, ` + metaExpr + ` AS meta,
	               t.search_name || ':' || t.search_orig_name AS bucket_key,
	               'magnet:?xt=urn:btih:' || encode(t.btih, 'hex') AS magnet
	          FROM jacorange_torrents t
	         WHERE NOT EXISTS (SELECT 1 FROM jacorange_torrent_sources s
	                            WHERE s.btih = t.btih AND s.topic_url <> '')
	       ) o
	ON CONFLICT (url) DO NOTHING`

	// One transaction: either the store is converted and the old tables are
	// gone, or nothing moved and the next start retries from scratch. Half a
	// conversion (rows copied, sources still there) would make the second run
	// insert on top of the first.
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, q := range []string{fromSources, fromOrphans} {
		if _, err := tx.Exec(ctx, q); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx,
		`SELECT setval('torrents_seq_id_seq', GREATEST((SELECT coalesce(max(seq_id), 0) FROM torrents), 1))`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DROP TABLE jacorange_torrent_sources`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DROP TABLE jacorange_torrents`); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	var n int64
	_ = db.pool.QueryRow(ctx, `SELECT count(*) FROM torrents`).Scan(&n)
	log.Printf("pgdb: converted %d rows into torrents", n)
	return nil
}

// splitStatements cuts a DDL script into the statements Exec can run one by
// one. The scripts in this file contain no semicolons inside a literal, so a
// plain split is enough.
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
