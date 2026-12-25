package pgdb

import (
	"context"
	"testing"
)

// legacyDDL is the info-hash schema the store had before the flat table: one
// row per release plus a source row per tracker that carried it. It is
// reproduced here verbatim (the columns the conversion reads) so the test keeps
// working after the production code that created it is gone.
const legacyDDL = `
CREATE TABLE jacorange_torrents (
    btih             bytea       PRIMARY KEY,
    seq_id           bigserial   NOT NULL,
    title            text        NOT NULL DEFAULT '',
    name             text        NOT NULL DEFAULT '',
    original_name    text        NOT NULL DEFAULT '',
    search_name      text        NOT NULL DEFAULT '',
    search_orig_name text        NOT NULL DEFAULT '',
    release_year     integer     NOT NULL DEFAULT 0,
    size_bytes       bigint      NOT NULL DEFAULT 0,
    size_name        text        NOT NULL DEFAULT '',
    quality          integer     NOT NULL DEFAULT 0,
    video_type       text        NOT NULL DEFAULT '',
    voices           text[]      NOT NULL DEFAULT '{}',
    languages        text[]      NOT NULL DEFAULT '{}',
    seasons          integer[]   NOT NULL DEFAULT '{}',
    types            text[]      NOT NULL DEFAULT '{}',
    files            jsonb,
    trackers         text[]      NOT NULL DEFAULT '{}',
    seeders          integer     NOT NULL DEFAULT 0,
    leechers         integer     NOT NULL DEFAULT 0,
    is_private       boolean     NOT NULL DEFAULT false,
    kp_id            text        NOT NULL DEFAULT '',
    imdb_id          text        NOT NULL DEFAULT '',
    origin           text        NOT NULL DEFAULT 'tracker',
    raw_meta         jsonb       NOT NULL DEFAULT '{}'::jsonb,
    created_at       timestamptz NOT NULL DEFAULT now(),
    updated_at       timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE jacorange_torrent_sources (
    btih       bytea       NOT NULL,
    tracker    text        NOT NULL,
    topic_url  text        NOT NULL DEFAULT '',
    magnet     text        NOT NULL DEFAULT '',
    seeders    integer     NOT NULL DEFAULT 0,
    leechers   integer     NOT NULL DEFAULT 0,
    extra      jsonb       NOT NULL DEFAULT '{}'::jsonb,
    first_seen timestamptz NOT NULL DEFAULT now(),
    checked_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (btih, tracker)
);
CREATE TABLE jacorange_p2p_peers (
    public_key  bytea       PRIMARY KEY,
    addr        text        NOT NULL DEFAULT '',
    name        text        NOT NULL DEFAULT '',
    seq         bigint      NOT NULL DEFAULT 0,
    last_seen   timestamptz NOT NULL DEFAULT now(),
    valid_until timestamptz NOT NULL DEFAULT now(),
    active      boolean     NOT NULL DEFAULT true,
    trust_level integer     NOT NULL DEFAULT 1
)`

// An installation that still has the info-hash schema must come up on the flat
// table with its data intact: one row per tracker posting, one row for a
// release no tracker carried, the federation cursor where it was.
func TestPGDBLegacySchemaConversion(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()

	for _, q := range []string{`DROP TABLE torrents`, `DROP TABLE p2p_peers`} {
		if _, err := db.pool.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	for _, stmt := range splitStatements(legacyDDL) {
		if _, err := db.pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("legacy ddl: %v", err)
		}
	}

	const seed = `
INSERT INTO jacorange_torrents
    (btih, seq_id, title, name, original_name, search_name, search_orig_name, release_year,
     size_bytes, size_name, quality, video_type, voices, languages, seasons, types, files,
     trackers, seeders, leechers, is_private, kp_id, imdb_id, origin, raw_meta)
VALUES
    (decode('0123456789abcdef0123456789abcdef01234567', 'hex'), 41,
     'Матрица (1999) BDRip 1080p', 'Матрица', 'The Matrix', 'матрица', 'matrix', 1999,
     8000000000, '7.45 GB', 1080, 'BDRip', ARRAY['дубляж'], ARRAY['ru','en'], ARRAY[1,2],
     ARRAY['movie'], '[{"path":"matrix.mkv","length":1}]'::jsonb,
     ARRAY['udp://tracker.example:1337/announce'], 100, 10, true, '1234', 'tt0133093',
     'tracker', '{"downloadId":"dl-1"}'::jsonb),
    (decode('fedcba9876543210fedcba9876543210fedcba98', 'hex'), 42,
     'Одинокий релиз', 'Одинокий релиз', '', 'одинокий релиз', 'одинокий релиз', 2020,
     100, '100 B', 0, '', '{}', '{}', '{}', ARRAY['movie'], NULL,
     '{}', 0, 0, false, '', '', 'dht_spider', '{}'::jsonb);

INSERT INTO jacorange_torrent_sources (btih, tracker, topic_url, magnet, seeders, leechers) VALUES
    (decode('0123456789abcdef0123456789abcdef01234567', 'hex'), 'rutracker',
     'https://rutracker.example/1', 'magnet:?xt=urn:btih:0123456789ABCDEF0123456789ABCDEF01234567&dn=matrix', 100, 10),
    (decode('0123456789abcdef0123456789abcdef01234567', 'hex'), 'kinozal',
     'https://kinozal.example/2', 'magnet:?xt=urn:btih:0123456789ABCDEF0123456789ABCDEF01234567&dn=matrix', 40, 3);

INSERT INTO jacorange_p2p_peers (public_key, addr, name, seq, trust_level) VALUES
    (decode(repeat('ab', 32), 'hex'), '1.2.3.4:9117', 'node-a', 7, 2);
`
	if _, err := db.pool.Exec(ctx, seed); err != nil {
		t.Fatalf("seed: %v", err)
	}

	if err := db.migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	var legacyLeft bool
	if err := db.pool.QueryRow(ctx,
		`SELECT to_regclass('jacorange_torrents') IS NOT NULL OR to_regclass('jacorange_torrent_sources') IS NOT NULL`).
		Scan(&legacyLeft); err != nil {
		t.Fatalf("check legacy: %v", err)
	}
	if legacyLeft {
		t.Fatal("legacy tables still exist after the conversion")
	}

	rows, err := db.pool.Query(ctx, `SELECT url, tracker, sid, pir, title, original_title, relased,
	       size, quality, voices, seasons, kp_id, imdb_id, types, raw_meta->>'name', raw_meta->>'origin',
	       raw_meta->>'is_private', bucket_key, seq_id, btih IS NOT NULL
	  FROM torrents ORDER BY url`)
	if err != nil {
		t.Fatalf("select: %v", err)
	}
	defer rows.Close()
	type converted struct {
		url, tracker, title, originalTitle string
		sid, pir, relased, quality         int
		size                               int64
		name, origin, isPrivate, bucketKey string
		seq                                int64
		hasBtih                            bool
		voices, seasons, types             int
		kpID, imdbID                       string
	}
	var got []converted
	for rows.Next() {
		var (
			c                    converted
			voices, seasons, typ []string
			seasonsInt           []int32
		)
		if err := rows.Scan(&c.url, &c.tracker, &c.sid, &c.pir, &c.title, &c.originalTitle, &c.relased,
			&c.size, &c.quality, &voices, &seasonsInt, &c.kpID, &c.imdbID, &typ, &c.name, &c.origin,
			&c.isPrivate, &c.bucketKey, &c.seq, &c.hasBtih); err != nil {
			t.Fatalf("scan: %v", err)
		}
		c.voices, c.seasons, c.types = len(voices), len(seasonsInt), len(typ)
		_ = seasons
		got = append(got, c)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("converted rows = %d, want 3 (two postings + one orphan): %+v", len(got), got)
	}

	byURL := map[string]converted{}
	for _, c := range got {
		byURL[c.url] = c
	}
	rt, ok := byURL["https://rutracker.example/1"]
	if !ok {
		t.Fatalf("rutracker row missing: %+v", got)
	}
	if rt.tracker != "rutracker" || rt.title != "Матрица (1999) BDRip 1080p" ||
		rt.originalTitle != "The Matrix" || rt.relased != 1999 || rt.size != 8_000_000_000 ||
		rt.quality != 1080 || rt.kpID != "1234" || rt.imdbID != "tt0133093" {
		t.Fatalf("columns did not convert: %+v", rt)
	}
	if rt.sid != 100 || rt.pir != 10 || rt.voices != 1 || rt.seasons != 2 || rt.types != 1 {
		t.Fatalf("arrays/counters did not convert: %+v", rt)
	}
	if rt.name != "Матрица" || rt.origin != "tracker" || rt.isPrivate != "true" {
		t.Fatalf("raw_meta did not carry the leftovers: %+v", rt)
	}
	if rt.bucketKey != "матрица:matrix" {
		t.Fatalf("bucket_key = %q", rt.bucketKey)
	}
	if rt.seq != 41 {
		t.Fatalf("seq_id = %d, want 41 (the federation cursor must not move)", rt.seq)
	}
	if !rt.hasBtih {
		t.Fatal("btih was not converted")
	}
	kz, ok := byURL["https://kinozal.example/2"]
	if !ok || kz.tracker != "kinozal" || kz.sid != 40 {
		t.Fatalf("kinozal row = %+v", kz)
	}

	// The orphan release: its magnet stands in for the missing url.
	var orphan converted
	for _, c := range got {
		if c.origin == "dht_spider" {
			orphan = c
		}
	}
	if orphan.url == "" || orphan.url[:8] != "magnet:?" {
		t.Fatalf("orphan url = %q, want its magnet", orphan.url)
	}
	if orphan.hasBtih != true || orphan.bucketKey != "одинокий релиз:одинокий релиз" {
		t.Fatalf("orphan row = %+v", orphan)
	}

	// The sequence moved past the highest converted seq_id.
	var seqNow int64
	if err := db.pool.QueryRow(ctx, `SELECT nextval('torrents_seq_id_seq')`).Scan(&seqNow); err != nil {
		t.Fatalf("nextval: %v", err)
	}
	if seqNow <= 42 {
		t.Fatalf("sequence = %d, want > 42", seqNow)
	}

	// The peer table came along under its new name.
	var peers int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM p2p_peers`).Scan(&peers); err != nil {
		t.Fatalf("peers: %v", err)
	}
	if peers != 1 {
		t.Fatalf("peers = %d, want 1", peers)
	}

	// A second start must be a no-op: nothing to convert, nothing lost.
	if err := db.migrate(ctx); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM torrents`).Scan(&peers); err != nil {
		t.Fatalf("count: %v", err)
	}
	if peers != 3 {
		t.Fatalf("rows after second start = %d, want 3", peers)
	}
}
