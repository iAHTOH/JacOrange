package pgdb

import (
	"context"
	"os"
	"testing"

	"jacred/app"
)

// legacySchema is the table the bucket-shaped store used before the schema was
// keyed by info-hash (see git history of migrate.go, commit "postgres storage").
// It is spelled out here because the upgrade path has to work on a database
// that already holds data.
const legacySchema = `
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
	dsn := os.Getenv("JACRED_PG_DSN")
	if dsn == "" {
		t.Skip("JACRED_PG_DSN is not set — skipping PostgreSQL integration test")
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

	var torrents, sources, legacy int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM torrents`).Scan(&torrents); err != nil {
		t.Fatalf("count torrents: %v", err)
	}
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM torrent_sources`).Scan(&sources); err != nil {
		t.Fatalf("count sources: %v", err)
	}
	_ = db.pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.tables
	                            WHERE table_name = 'torrents_legacy'`).Scan(&legacy)
	if torrents != 1 {
		t.Fatalf("torrents = %d, want 1 (two urls, one info-hash)", torrents)
	}
	if sources != 2 {
		t.Fatalf("sources = %d, want 2", sources)
	}
	if legacy != 0 {
		t.Fatal("torrents_legacy was left behind")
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
		"torrents_kp_id_idx", "torrents_imdb_id_idx", "torrents_search_alias_idx",
		"torrents_seq_id_idx", "torrents_updated_at_idx",
		"torrents_search_name_trgm_idx", "torrents_search_orig_name_trgm_idx",
	} {
		var table string
		err := db.pool.QueryRow(ctx, `SELECT tablename FROM pg_indexes WHERE indexname = $1`, idx).Scan(&table)
		if err != nil {
			t.Fatalf("index %s is missing after the migration: %v", idx, err)
		}
		if table != "torrents" {
			t.Fatalf("index %s belongs to %q, want the new torrents table", idx, table)
		}
	}
	// And the indexes nothing queries must not come back — neither from the old
	// table's names nor from a fresh migration of the btih schema.
	for _, idx := range []string{
		"torrents_title_trgm_idx", "torrents_name_trgm_idx",
		"torrents_original_name_trgm_idx", "torrents_trackers_idx",
		"torrent_sources_topic_url_idx", "legacy_torrents_title_trgm_idx",
	} {
		var table string
		err := db.pool.QueryRow(ctx, `SELECT tablename FROM pg_indexes WHERE indexname = $1`, idx).Scan(&table)
		if err == nil {
			t.Fatalf("obsolete index %s still exists on %q", idx, table)
		}
	}
}
