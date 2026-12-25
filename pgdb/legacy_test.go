package pgdb

import (
	"context"
	"os"
	"testing"
	"time"

	"jacorange/app"
)

// legacySchema is the table the bucket-shaped store used before the schema was
// keyed by info-hash (see git history of migrate.go, commit "postgres storage").
// It is spelled out here because the upgrade path has to work on a database
// that already holds data.
//
// The names are the ones that release used — `torrents`, not
// `jacorange_torrents`: a database from then is renamed first and converted
// second, and this test covers both steps in one start.
const legacySchema = `
DROP TABLE IF EXISTS jacorange_torrent_sources, jacorange_torrents, jacorange_torrents_legacy, jacorange_p2p_peers;
DROP TABLE IF EXISTS torrent_sources, torrents, torrents_legacy, p2p_peers;
CREATE TABLE torrents (
    id             text PRIMARY KEY,
    tracker        text NOT NULL DEFAULT '',
    url            text NOT NULL UNIQUE,
    title          text NOT NULL DEFAULT '',
    name           text NOT NULL DEFAULT '',
    original_title text NOT NULL DEFAULT '',
    relased        integer NOT NULL DEFAULT 0,
    size           bigint NOT NULL DEFAULT 0,
    size_name      text NOT NULL DEFAULT '',
    create_time    timestamptz,
    update_time    timestamptz,
    sid            integer NOT NULL DEFAULT 0,
    pir            integer NOT NULL DEFAULT 0,
    magnet         text NOT NULL DEFAULT '',
    videotype      text NOT NULL DEFAULT '',
    quality        integer NOT NULL DEFAULT 0,
    voices         text[] NOT NULL DEFAULT '{}',
    seasons        integer[] NOT NULL DEFAULT '{}',
    languages      text[] NOT NULL DEFAULT '{}',
    kp_id          text NOT NULL DEFAULT '',
    imdb_id        text NOT NULL DEFAULT '',
    types          text[] NOT NULL DEFAULT '{}',
    search_name    text NOT NULL DEFAULT '',
    search_orig    text NOT NULL DEFAULT '',
    raw_meta       jsonb NOT NULL DEFAULT '{}'::jsonb
);
CREATE INDEX torrents_kp_id_idx ON torrents (kp_id);
CREATE INDEX torrents_imdb_id_idx ON torrents (imdb_id);
CREATE INDEX torrents_tracker_idx ON torrents (tracker);
`

// A database created by the bucket-shaped schema must come up as the btih one
// with its data — and with the indexes of the *new* table, which is where the
// legacy index names would get in the way.
func TestPGDBLegacySchemaMigration(t *testing.T) {
	dsn := os.Getenv("JACORANGE_PG_DSN")
	if dsn == "" {
		t.Skip("JACORANGE_PG_DSN is not set — skipping PostgreSQL integration test")
	}
	cfg := app.DefaultConfig()
	cfg.Postgres.Enable = true
	cfg.Postgres.DSN = dsn
	cfg.Postgres.MaxConns = 5

	// Build the legacy database by hand, then start the store on top of it.
	first, err := New(cfg, t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if _, err := first.pool.Exec(ctx, legacySchema); err != nil {
		first.Close()
		t.Fatalf("build legacy schema: %v", err)
	}
	if _, err := first.pool.Exec(ctx, `
		INSERT INTO torrents (id, tracker, url, title, name, original_title, relased, size, sid, pir,
		                      magnet, quality, types, search_name, search_orig, kp_id, raw_meta)
		VALUES
		('h1', 'rutracker', 'https://rutracker.example/1', 'Матрица (1999) BDRip 1080p', 'Матрица',
		 'The Matrix', 1999, 7999376588, 100, 10,
		 'magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567&tr=udp%3A%2F%2Ftr.rutracker.example%3A80',
		 1080, '{movie}', 'матрица', 'matrix', '4368585', '{"downloadId":"dl-1"}'),
		('h2', 'kinozal', 'https://kinozal.example/2', 'Матрица (1999) BDRip 1080p', 'Матрица',
		 'The Matrix', 1999, 7999376588, 250, 40,
		 'magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567&tr=udp%3A%2F%2Ftr.kinozal.example%3A80',
		 1080, '{movie}', 'матрица', 'matrix', '4368585', '{}'),
		('h3', 'rutor', 'https://rutor.example/3', 'Без магнита', 'Без магнита', '', 0, 0, 0, 0, '', 0,
		 '{movie}', 'безмагнита', 'безмагнита', '', '{}')
	`); err != nil {
		first.Close()
		t.Fatalf("seed legacy rows: %v", err)
	}
	first.Close()

	db, err := New(cfg, t.TempDir())
	if err != nil {
		t.Fatalf("New over legacy schema: %v", err)
	}
	defer db.Close()

	var torrents, sources, legacy, oldNames int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM jacorange_torrents`).Scan(&torrents); err != nil {
		t.Fatalf("count torrents: %v", err)
	}
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM jacorange_torrent_sources`).Scan(&sources); err != nil {
		t.Fatalf("count sources: %v", err)
	}
	_ = db.pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.tables
	                            WHERE table_name = 'jacorange_torrents_legacy'`).Scan(&legacy)
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.tables
	                                WHERE table_schema = current_schema()
	                                  AND table_name IN ('torrents', 'torrent_sources', 'torrents_legacy', 'p2p_peers')`).
		Scan(&oldNames); err != nil {
		t.Fatalf("count old names: %v", err)
	}
	if torrents != 1 {
		t.Fatalf("torrents = %d, want 1 (two urls, one info-hash)", torrents)
	}
	if sources != 2 {
		t.Fatalf("sources = %d, want 2", sources)
	}
	if legacy != 0 {
		t.Fatal("jacorange_torrents_legacy was left behind")
	}
	if oldNames != 0 {
		t.Fatalf("%d tables still carry the pre-rename names", oldNames)
	}

	// The migrated record must be readable and searchable exactly as before.
	items, err := db.Search("", "Матрица", "", 1999, 0)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("search results = %d, want 1", len(items))
	}
	if items[0]["title"] != "Матрица (1999) BDRip 1080p" || items[0]["downloadId"] != "dl-1" {
		t.Fatalf("migrated record = %#v", items[0])
	}

	// The new table owns the indexes whose names the legacy table was using.
	for _, idx := range []string{
		"jacorange_torrents_kp_id_idx", "jacorange_torrents_imdb_id_idx", "jacorange_torrents_search_alias_idx",
		"jacorange_torrents_seq_id_idx", "jacorange_torrents_updated_at_idx",
		"jacorange_torrents_search_name_trgm_idx", "jacorange_torrents_search_orig_name_trgm_idx",
	} {
		var table string
		err := db.pool.QueryRow(ctx, `SELECT tablename FROM pg_indexes WHERE indexname = $1`, idx).Scan(&table)
		if err != nil {
			t.Fatalf("index %s is missing after the migration: %v", idx, err)
		}
		if table != "jacorange_torrents" {
			t.Fatalf("index %s belongs to %q, want the new torrents table", idx, table)
		}
	}
	// And the indexes nothing queries must not come back — neither from the old
	// table's names nor from a fresh migration of the btih schema.
	for _, idx := range []string{
		"jacorange_torrents_title_trgm_idx", "jacorange_torrents_name_trgm_idx",
		"jacorange_torrents_original_name_trgm_idx", "jacorange_torrents_trackers_idx",
		"jacorange_torrent_sources_topic_url_idx", "legacy_torrents_title_trgm_idx",
	} {
		var table string
		err := db.pool.QueryRow(ctx, `SELECT tablename FROM pg_indexes WHERE indexname = $1`, idx).Scan(&table)
		if err == nil {
			t.Fatalf("obsolete index %s still exists on %q", idx, table)
		}
	}
}

// A database written by the release before the project was renamed holds the
// same schema under the old object names. Nothing is copied or rebuilt: the
// tables, their indexes and the seq_id sequence are renamed in place, so a live
// store comes up under the new names with every row where it was.
func TestPGDBRenamesLegacyObjects(t *testing.T) {
	dsn := os.Getenv("JACORANGE_PG_DSN")
	if dsn == "" {
		t.Skip("JACORANGE_PG_DSN is not set — skipping PostgreSQL integration test")
	}
	cfg := app.DefaultConfig()
	cfg.Postgres.Enable = true
	cfg.Postgres.DSN = dsn
	cfg.Postgres.MaxConns = 5
	ctx := context.Background()

	// Start from an empty database, build the current schema, put one record
	// in it, then rename every object back to the previous release's names.
	clean, err := New(cfg, t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for _, stmt := range []string{
		`DROP TABLE IF EXISTS torrent_sources, torrents, torrents_legacy, p2p_peers`,
		`DROP TABLE IF EXISTS jacorange_torrent_sources, jacorange_torrents, jacorange_torrents_legacy, jacorange_p2p_peers`,
	} {
		if _, err := clean.pool.Exec(ctx, stmt); err != nil {
			clean.Close()
			t.Fatalf("clean: %v", err)
		}
	}
	clean.Close()

	db, err := New(cfg, t.TempDir()) // creates the current schema from scratch
	if err != nil {
		t.Fatalf("New (current schema): %v", err)
	}
	key, bucket := sampleTorrents()
	if err := db.SaveBucket(key, bucket, time.Now().UTC()); err != nil {
		db.Close()
		t.Fatalf("SaveBucket: %v", err)
	}
	if _, err := db.pool.Exec(ctx, `
		ALTER TABLE jacorange_torrents RENAME TO torrents;
		ALTER TABLE jacorange_torrent_sources RENAME TO torrent_sources;
		ALTER TABLE jacorange_p2p_peers RENAME TO p2p_peers;
		DO $$
		DECLARE r record;
		BEGIN
			FOR r IN SELECT c.relname FROM pg_class c
			           JOIN pg_index i ON i.indexrelid = c.oid
			           JOIN pg_class t ON t.oid = i.indrelid
			           JOIN pg_namespace n ON n.oid = c.relnamespace
			          WHERE n.nspname = current_schema()
			            AND t.relname IN ('torrents', 'torrent_sources', 'p2p_peers')
			            AND c.relname LIKE 'jacorange\_%'
			LOOP
				EXECUTE format('ALTER INDEX %I RENAME TO %I', r.relname, substr(r.relname, 11));
			END LOOP;
			FOR r IN SELECT c.relname FROM pg_class c
			           JOIN pg_namespace n ON n.oid = c.relnamespace
			          WHERE n.nspname = current_schema() AND c.relkind = 'S'
			            AND c.relname LIKE 'jacorange\_%'
			LOOP
				EXECUTE format('ALTER SEQUENCE %I RENAME TO %I', r.relname, substr(r.relname, 11));
			END LOOP;
		END $$`); err != nil {
		db.Close()
		t.Fatalf("dress down to the old names: %v", err)
	}
	db.Close()

	// A new start must find the old names and rename everything in place.
	db, err = New(cfg, t.TempDir())
	if err != nil {
		t.Fatalf("New over the old names: %v", err)
	}
	defer db.Close()

	var oldNames, rows, seqExists int
	if err := db.pool.QueryRow(ctx, `
		SELECT count(*) FROM information_schema.tables
		 WHERE table_schema = current_schema()
		   AND table_name IN ('torrents', 'torrent_sources', 'p2p_peers')`).Scan(&oldNames); err != nil {
		t.Fatalf("count old names: %v", err)
	}
	if oldNames != 0 {
		t.Fatalf("%d tables kept the old names", oldNames)
	}
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM jacorange_torrents`).Scan(&rows); err != nil {
		t.Fatalf("count torrents: %v", err)
	}
	if rows != 1 {
		t.Fatalf("torrents = %d, want the saved row", rows)
	}
	if err := db.pool.QueryRow(ctx, `
		SELECT count(*) FROM pg_class c
		  JOIN pg_namespace n ON n.oid = c.relnamespace
		 WHERE n.nspname = current_schema() AND c.relkind = 'S'
		   AND c.relname = 'jacorange_torrents_seq_id_seq'`).Scan(&seqExists); err != nil {
		t.Fatalf("sequence lookup: %v", err)
	}
	if seqExists != 1 {
		t.Fatal("jacorange_torrents_seq_id_seq is missing — the next insert would fail")
	}
	// The sequence has to keep counting from where it was, not from 1: the
	// federation delta orders records by seq_id, and a repeated value would
	// hide rows from every peer.
	var seqID int64
	if err := db.pool.QueryRow(ctx, `SELECT seq_id FROM jacorange_torrents LIMIT 1`).Scan(&seqID); err != nil {
		t.Fatalf("read seq_id: %v", err)
	}
	var next int64
	if err := db.pool.QueryRow(ctx, `SELECT nextval('jacorange_torrents_seq_id_seq')`).Scan(&next); err != nil {
		t.Fatalf("nextval: %v", err)
	}
	if next <= seqID {
		t.Fatalf("nextval = %d, want it above the stored seq_id %d", next, seqID)
	}
}
