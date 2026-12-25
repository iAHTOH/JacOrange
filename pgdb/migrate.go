package pgdb

import (
	"context"
	"encoding/json"
	"log"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"jacorange/core"
	"jacorange/internal/p2p"
)

// The schema is keyed by info-hash. That is the one identifier every source
// agrees on: a tracker calls the same torrent by its topic url, the DHT by its
// btih, a .torrent file by its info dict. Everything else — one row per
// tracker, several announce lists, the seeders each tracker reports, the
// federation's publication order — hangs off that key.
const schemaSQL = `
CREATE TABLE IF NOT EXISTS jacorange_torrents (
    btih             bytea       PRIMARY KEY CHECK (octet_length(btih) = 20),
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

CREATE TABLE IF NOT EXISTS jacorange_torrent_sources (
    btih       bytea       NOT NULL REFERENCES jacorange_torrents (btih) ON DELETE CASCADE,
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

CREATE TABLE IF NOT EXISTS jacorange_p2p_peers (
    public_key  bytea       PRIMARY KEY,
    addr        text        NOT NULL DEFAULT '',
    name        text        NOT NULL DEFAULT '',
    seq         bigint      NOT NULL DEFAULT 0,
    last_seen   timestamptz NOT NULL DEFAULT now(),
    valid_until timestamptz NOT NULL DEFAULT now(),
    active      boolean     NOT NULL DEFAULT true,
    trust_level integer     NOT NULL DEFAULT 1
)`

// fixupSQL carries the columns that were added to a table after its first
// release. CREATE TABLE IF NOT EXISTS does nothing on a database that already
// has the table, so without these an upgraded node keeps the old shape and the
// first write that names a new column fails.
const fixupSQL = `
ALTER TABLE jacorange_p2p_peers ADD COLUMN IF NOT EXISTS trust_level integer NOT NULL DEFAULT 1;
ALTER TABLE jacorange_torrents DROP COLUMN IF EXISTS magnet`

// btreeIdxSQL holds the indexes that need nothing but core PostgreSQL.
const btreeIdxSQL = `
CREATE INDEX IF NOT EXISTS jacorange_torrents_seq_id_idx ON jacorange_torrents (seq_id);
CREATE INDEX IF NOT EXISTS jacorange_torrents_updated_at_idx ON jacorange_torrents (updated_at);
CREATE INDEX IF NOT EXISTS jacorange_torrents_search_alias_idx ON jacorange_torrents (search_name, search_orig_name);
CREATE INDEX IF NOT EXISTS jacorange_torrents_kp_id_idx ON jacorange_torrents (kp_id) WHERE kp_id <> '';
CREATE INDEX IF NOT EXISTS jacorange_torrents_imdb_id_idx ON jacorange_torrents (imdb_id) WHERE imdb_id <> '';
CREATE INDEX IF NOT EXISTS jacorange_torrent_sources_tracker_idx ON jacorange_torrent_sources (tracker);
CREATE INDEX IF NOT EXISTS jacorange_p2p_peers_valid_until_idx ON jacorange_p2p_peers (valid_until)`

// trgmIdxSQL holds the fuzzy-search indexes. They need pg_trgm, so they are
// applied separately and a failure is a warning rather than a fatal error —
// the store stays fully functional with btree indexes alone, just slower on
// substring searches.
//
// Only the two columns the search filters on are indexed: MatchingKeys
// (index.go) asks for search_name/search_orig_name, and nothing in the store
// ever runs title LIKE or name LIKE. The trgm indexes over title, name and
// original_name were 152 MB of index nobody read (pg_stat_user_indexes: 0
// scans) and are dropped by obsoleteIdxSQL below.
const trgmIdxSQL = `
CREATE INDEX IF NOT EXISTS jacorange_torrents_search_name_trgm_idx ON jacorange_torrents USING gin (search_name gin_trgm_ops);
CREATE INDEX IF NOT EXISTS jacorange_torrents_search_orig_name_trgm_idx ON jacorange_torrents USING gin (search_orig_name gin_trgm_ops)`

// obsoleteIdxSQL drops indexes that earlier versions created and nothing
// queries. Kept as an explicit list so an upgraded database sheds them without
// a manual step: DROP INDEX takes an exclusive lock for a moment and frees the
// files immediately, which is the point — at 371 MB of indexes the unused five
// were 220 MB of the database.
//
//   - jacorange_torrents_title_trgm_idx / jacorange_torrents_name_trgm_idx / jacorange_torrents_original_name_trgm_idx:
//     the search never looks at these columns (see trgmIdxSQL);
//   - jacorange_torrent_sources_topic_url_idx: topic_url is only ever looked up together
//     with btih, which is the primary key already;
//   - jacorange_torrents_trackers_idx: nothing filters on the trackers array (the
//     per-tracker list lives in jacorange_torrent_sources.tracker, which is indexed).
const obsoleteIdxSQL = `
DROP INDEX IF EXISTS jacorange_torrents_title_trgm_idx;
DROP INDEX IF EXISTS jacorange_torrents_name_trgm_idx;
DROP INDEX IF EXISTS jacorange_torrents_original_name_trgm_idx;
DROP INDEX IF EXISTS jacorange_torrent_sources_topic_url_idx;
DROP INDEX IF EXISTS jacorange_torrents_trackers_idx`

// ddlTimeout bounds the schema part of migrate: creating tables and indexes
// over 400k rows is fast, and a slow one means the database is in trouble.
const ddlTimeout = 60 * time.Second

// migrate applies the schema. Idempotent: every statement is IF NOT EXISTS, so
// it runs on every start. A database created by the earlier bucket-file-shaped
// schema is renamed to jacorange_torrents_legacy and then converted row by row.
func (db *DB) migrate(ctx context.Context) error {
	ddlCtx, cancel := context.WithTimeout(ctx, ddlTimeout)
	defer cancel()
	if err := db.renameLegacyObjects(ddlCtx); err != nil {
		return err
	}
	if renamed, err := db.renameLegacyTable(ddlCtx); err != nil {
		return err
	} else if renamed {
		log.Printf("pgdb: legacy torrents table detected — migrating to the btih schema")
	}
	trgm := true
	if _, err := db.pool.Exec(ddlCtx, `CREATE EXTENSION IF NOT EXISTS pg_trgm`); err != nil {
		trgm = false
		log.Printf("pgdb: warning: could not enable pg_trgm (%v) — fuzzy (GIN) indexes will be skipped", err)
	}
	for _, stmt := range splitStatements(schemaSQL) {
		if _, err := db.pool.Exec(ddlCtx, stmt); err != nil {
			return err
		}
	}
	for _, stmt := range splitStatements(fixupSQL) {
		if _, err := db.pool.Exec(ddlCtx, stmt); err != nil {
			return err
		}
	}
	for _, stmt := range splitStatements(obsoleteIdxSQL) {
		if _, err := db.pool.Exec(ddlCtx, stmt); err != nil {
			log.Printf("pgdb: warning: obsolete index: %v", err)
		}
	}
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
	if err := db.stripMetaAliases(ctx); err != nil {
		log.Printf("pgdb: warning: raw_meta cleanup: %v", err)
	}
	return db.migrateLegacyRows(ctx)
}

// stripMetaAliases removes the search aliases from raw_meta of rows written
// before they became columns. The values are already in search_name and
// search_orig_name (_sn and _so were what the bucket key was made of, and
// recordKeys no longer lets them into raw_meta), so the copies were 33 MB of
// jsonb repeating the same two strings on 410k rows.
//
// The check runs on every start but costs one scan that stops at the first hit:
// a clean database pays a few hundred milliseconds, a dirty one does the work
// in batches of 20k by primary key so no single transaction rewrites the table.
func (db *DB) stripMetaAliases(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	var dirty bool
	if err := db.pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM jacorange_torrents WHERE raw_meta ? '_sn' OR raw_meta ? '_so')`).Scan(&dirty); err != nil {
		return err
	}
	if !dirty {
		return nil
	}
	const batch = 20000
	var last []byte
	var total int64
	for {
		rows, err := db.pool.Query(ctx, `
			SELECT btih FROM jacorange_torrents
			 WHERE ($1::bytea IS NULL OR btih > $1)
			   AND (raw_meta ? '_sn' OR raw_meta ? '_so')
			 ORDER BY btih LIMIT $2`, last, batch)
		if err != nil {
			return err
		}
		hashes := make([][]byte, 0, batch)
		for rows.Next() {
			var h []byte
			if err := rows.Scan(&h); err != nil {
				rows.Close()
				return err
			}
			hashes = append(hashes, h)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(hashes) == 0 {
			break
		}
		last = hashes[len(hashes)-1]
		tag, err := db.pool.Exec(ctx,
			`UPDATE jacorange_torrents SET raw_meta = raw_meta - '_sn' - '_so' WHERE btih = ANY($1)`, hashes)
		if err != nil {
			return err
		}
		total += tag.RowsAffected()
	}
	if total > 0 {
		log.Printf("pgdb: stripped search aliases from raw_meta of %d torrents", total)
	}
	return nil
}

// ownTables are the relations this store creates and therefore renames: every
// one of them carries the project name so the database cannot be confused with
// an earlier JacOrange instance's tables or with another application's.
var ownTables = []string{
	"jacorange_torrents",
	"jacorange_torrent_sources",
	"jacorange_p2p_peers",
}

// renameLegacyObjects brings a database created by an earlier release up to
// the current object names: tables, their indexes and the seq_id sequence.
//
// The objects are renamed rather than copied, so an upgrade is a catalogue
// update — a 400k-row table moves in milliseconds and no row is rewritten.
// Nothing is renamed when the new name is already taken, which is what makes
// this safe to run on every start.
func (db *DB) renameLegacyObjects(ctx context.Context) error {
	renames := [][2]string{
		{"torrents", "jacorange_torrents"},
		{"torrent_sources", "jacorange_torrent_sources"},
		{"p2p_peers", "jacorange_p2p_peers"},
		{"torrents_legacy", "jacorange_torrents_legacy"},
	}
	for _, r := range renames {
		old, new := r[0], r[1]
		var hasOld, hasNew bool
		err := db.pool.QueryRow(ctx, `
			SELECT
				EXISTS (SELECT 1 FROM information_schema.tables
				         WHERE table_schema = current_schema() AND table_name = $1),
				EXISTS (SELECT 1 FROM information_schema.tables
				         WHERE table_schema = current_schema() AND table_name = $2)`, old, new).Scan(&hasOld, &hasNew)
		if err != nil {
			return err
		}
		if !hasOld || hasNew {
			continue
		}
		if _, err := db.pool.Exec(ctx,
			`ALTER TABLE `+pgx.Identifier{old}.Sanitize()+` RENAME TO `+pgx.Identifier{new}.Sanitize()); err != nil {
			return err
		}
		log.Printf("pgdb: renamed table %s to %s", old, new)
	}
	if err := db.renameLegacyIndexes(ctx); err != nil {
		return err
	}
	return db.renameLegacySequence(ctx)
}

// renameLegacyIndexes renames the indexes a table rename leaves behind: the
// name of an index survives ALTER TABLE, so after the rename the btree and
// trgm indexes of the store are still called torrents_*. Left alone, every
// CREATE INDEX IF NOT EXISTS below would find the name taken and skip itself.
func (db *DB) renameLegacyIndexes(ctx context.Context) error {
	rows, err := db.pool.Query(ctx, `
		SELECT c.relname
		  FROM pg_class c
		  JOIN pg_index i ON i.indexrelid = c.oid
		  JOIN pg_class t ON t.oid = i.indrelid
		  JOIN pg_namespace n ON n.oid = c.relnamespace
		 WHERE n.nspname = current_schema()
		   AND t.relname = ANY($1)
		   AND c.relname NOT LIKE 'jacorange\_%'
		   AND c.relname NOT LIKE 'legacy\_%'`, ownTables)
	if err != nil {
		return err
	}
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return err
		}
		names = append(names, name)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, name := range names {
		if _, err := db.pool.Exec(ctx,
			`ALTER INDEX `+pgx.Identifier{name}.Sanitize()+` RENAME TO `+pgx.Identifier{"jacorange_" + name}.Sanitize()); err != nil {
			return err
		}
	}
	if len(names) > 0 {
		log.Printf("pgdb: renamed %d indexes to the jacorange_ prefix", len(names))
	}
	return nil
}

// renameLegacySequence renames the seq_id sequence. A bigserial sequence is
// named after the table when it is created but does not follow the table
// through ALTER TABLE, and the federation delta reads nextval() by name.
func (db *DB) renameLegacySequence(ctx context.Context) error {
	const seqSQL = `SELECT EXISTS (
		SELECT 1 FROM pg_class c
		  JOIN pg_namespace n ON n.oid = c.relnamespace
		 WHERE n.nspname = current_schema() AND c.relkind = 'S' AND c.relname = $1)`
	var hasOld, hasNew bool
	if err := db.pool.QueryRow(ctx, seqSQL, "torrents_seq_id_seq").Scan(&hasOld); err != nil {
		return err
	}
	if !hasOld {
		return nil
	}
	if err := db.pool.QueryRow(ctx, seqSQL, "jacorange_torrents_seq_id_seq").Scan(&hasNew); err != nil {
		return err
	}
	if hasNew {
		return nil
	}
	if _, err := db.pool.Exec(ctx,
		`ALTER SEQUENCE torrents_seq_id_seq RENAME TO jacorange_torrents_seq_id_seq`); err != nil {
		return err
	}
	log.Printf("pgdb: renamed sequence torrents_seq_id_seq to jacorange_torrents_seq_id_seq")
	return nil
}

// renameLegacyTable moves a bucket-file-shaped `jacorange_torrents` table out of the way.
// The old table is recognised by its `id` column (a hash of the url); the new
// one has `btih` and no `id`. The legacy rows are converted by migrateLegacyRows
// on the same start, so an upgrade loses nothing.
func (db *DB) renameLegacyTable(ctx context.Context) (bool, error) {
	var hasID, hasBtih bool
	err := db.pool.QueryRow(ctx, `
		SELECT
			EXISTS (SELECT 1 FROM information_schema.columns
			         WHERE table_schema = current_schema() AND table_name = 'jacorange_torrents' AND column_name = 'id'),
			EXISTS (SELECT 1 FROM information_schema.columns
			         WHERE table_schema = current_schema() AND table_name = 'jacorange_torrents' AND column_name = 'btih')
	`).Scan(&hasID, &hasBtih)
	if err != nil {
		return false, err
	}
	if !hasID || hasBtih {
		return false, nil
	}
	if _, err := db.pool.Exec(ctx, `ALTER TABLE jacorange_torrents RENAME TO jacorange_torrents_legacy`); err != nil {
		return false, err
	}
	// The legacy table's indexes keep their names across a rename, and the new
	// table wants those names (jacorange_torrents_kp_id_idx, …). Left in place, every
	// CREATE INDEX IF NOT EXISTS below would see the name taken and skip
	// itself, leaving the new table without its indexes once the legacy table
	// is dropped. The old indexes are of no use to the migration anyway.
	if _, err := db.pool.Exec(ctx, `
		DO $$
		DECLARE r record;
		BEGIN
			FOR r IN SELECT indexname FROM pg_indexes
			          WHERE schemaname = current_schema() AND tablename = 'jacorange_torrents_legacy'
			LOOP
				EXECUTE format('ALTER INDEX %I RENAME TO %I', r.indexname, 'legacy_' || r.indexname);
			END LOOP;
		END $$`); err != nil {
		return false, err
	}
	return true, nil
}

// legacyRow is one record of the pre-btih schema, as far as the conversion
// needs it.
type legacyRow struct {
	Tracker    string
	URL        string
	Title      string
	Name       string
	OrigTitle  string
	Relased    int32
	Size       int64
	SizeName   string
	CreateTime *time.Time
	UpdateTime *time.Time
	Sid        int32
	Pir        int32
	Magnet     string
	VideoType  string
	Quality    int32
	Voices     []string
	Seasons    []int32
	Languages  []string
	KpID       string
	ImdbID     string
	Types      []string
	SearchName string
	SearchOrig string
	RawMeta    []byte
}

// migrateLegacyRows converts the rows of the pre-btih table into records of the
// btih-keyed one: one torrent per info-hash, one source per tracker. A row whose
// magnet carries no usable info-hash has nothing to key on — it is counted and
// reported rather than dropped without a trace.
func (db *DB) migrateLegacyRows(ctx context.Context) error {
	var exists bool
	if err := db.pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM information_schema.tables
		                WHERE table_schema = current_schema() AND table_name = 'jacorange_torrents_legacy')
	`).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return nil
	}

	rows, err := db.pool.Query(ctx, `
		SELECT tracker, url, title, name, original_title, relased, size, size_name,
		       create_time, update_time, sid, pir, magnet, videotype, quality,
		       voices, seasons, languages, kp_id, imdb_id, types, search_name, search_orig, raw_meta
		  FROM jacorange_torrents_legacy`)
	if err != nil {
		return err
	}
	var (
		batch   []p2p.Record
		sources [][]sourceRow
		total   int
		skipped int
	)
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if _, err := db.upsertRecords(ctx, batch, sources); err != nil {
			return err
		}
		batch = batch[:0]
		sources = sources[:0]
		return nil
	}
	for rows.Next() {
		var r legacyRow
		if err := rows.Scan(&r.Tracker, &r.URL, &r.Title, &r.Name, &r.OrigTitle, &r.Relased,
			&r.Size, &r.SizeName, &r.CreateTime, &r.UpdateTime, &r.Sid, &r.Pir, &r.Magnet,
			&r.VideoType, &r.Quality, &r.Voices, &r.Seasons, &r.Languages, &r.KpID, &r.ImdbID,
			&r.Types, &r.SearchName, &r.SearchOrig, &r.RawMeta); err != nil {
			rows.Close()
			return err
		}
		total++
		btih, ok := core.MagnetBTIH(r.Magnet)
		if !ok {
			skipped++
			continue
		}
		batch = append(batch, legacyToRecord(btih, r))
		sources = append(sources, []sourceRow{{
			tracker:  r.Tracker,
			topicURL: r.URL,
			magnet:   r.Magnet,
			seeders:  int(r.Sid),
			leechers: int(r.Pir),
		}})
		if len(batch) >= 500 {
			if err := flush(); err != nil {
				rows.Close()
				return err
			}
			if total%50000 < 500 {
				log.Printf("pgdb: legacy migration: %d rows converted", total)
			}
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if err := flush(); err != nil {
		return err
	}
	if _, err := db.pool.Exec(ctx, `DROP TABLE jacorange_torrents_legacy`); err != nil {
		return err
	}
	log.Printf("pgdb: migrated %d legacy rows to the btih schema (%d without an info-hash skipped)",
		total-skipped, skipped)
	return nil
}

// legacyToRecord rebuilds a record from the columns of the old schema. The
// fields it had no column for stay empty; the old row kept them in raw_meta,
// which is read back here.
func legacyToRecord(btih [20]byte, r legacyRow) p2p.Record {
	rec := p2p.Record{
		Btih:           btih,
		Title:          r.Title,
		Name:           r.Name,
		OriginalName:   r.OrigTitle,
		SearchName:     r.SearchName,
		SearchOrigName: r.SearchOrig,
		ReleaseYear:    int(r.Relased),
		SizeBytes:      r.Size,
		SizeName:       r.SizeName,
		Quality:        int(r.Quality),
		VideoType:      r.VideoType,
		Voices:         r.Voices,
		Languages:      r.Languages,
		Types:          r.Types,
		Seasons:        int32ToInts(r.Seasons),
		Seeders:        int(r.Sid),
		Leechers:       int(r.Pir),
		KpID:           r.KpID,
		ImdbID:         r.ImdbID,
		Magnet:         r.Magnet,
		Origin:         p2p.OriginTracker,
	}
	if r.CreateTime != nil {
		rec.CreatedAt = r.CreateTime.UTC()
	}
	if r.UpdateTime != nil {
		rec.UpdatedAt = r.UpdateTime.UTC()
	}
	if len(r.RawMeta) > 0 {
		var meta map[string]any
		if err := json.Unmarshal(r.RawMeta, &meta); err == nil {
			// Times and search aliases are columns of the new table.
			delete(meta, "updateTime")
			delete(meta, "createTime")
			delete(meta, "_sn")
			delete(meta, "_so")
			rec.RawMeta = meta
		}
	}
	return rec
}

func int32ToInts(in []int32) []int {
	if len(in) == 0 {
		return nil
	}
	out := make([]int, 0, len(in))
	for _, v := range in {
		out = append(out, int(v))
	}
	return out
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
