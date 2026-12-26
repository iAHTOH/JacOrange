package pgdb

import (
	"context"
	"log"
	"sort"
	"strings"
	"time"

	"jacorange/storage"
)

// masterRefreshInterval bounds how often the in-memory bucket index is rebuilt
// while writes are streaming in. MasterEntries is called by search and by
// /stats, and a parse cycle saves hundreds of buckets; rebuilding the index per
// save would turn the GROUP BY below into a hot spot.
const masterRefreshInterval = 2 * time.Second

// masterCacheTTL bounds how long a clean index may be reused without asking
// PostgreSQL again. Writes invalidate it immediately (after the throttle), and
// the TTL only protects against changes made by another process or a change
// this process never observed.
const masterCacheTTL = 30 * time.Second

func (db *DB) invalidateMaster() {
	db.indexMu.Lock()
	db.masterDirty = true
	db.masterGen++
	db.indexMu.Unlock()
}

// queryMaster builds the bucket index straight from the table: one entry per
// bucket key, carrying its newest update time. The btree on bucket_key makes
// this an index-only scan.
func (db *DB) queryMaster() (map[string]storage.TorrentInfo, error) {
	return db.queryMasterContext(context.Background())
}

func (db *DB) queryMasterContext(ctx context.Context) (map[string]storage.TorrentInfo, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	rows, err := db.pool.Query(ctx,
		`SELECT bucket_key, max(update_time)
		   FROM torrents
		  GROUP BY bucket_key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]storage.TorrentInfo{}
	for rows.Next() {
		var (
			key       string
			maxUpdate *time.Time
		)
		if err := rows.Scan(&key, &maxUpdate); err != nil {
			return nil, err
		}
		ti := storage.TorrentInfo{}
		if maxUpdate != nil {
			ti.UpdateTime = maxUpdate.UTC()
			ti.FileTime = storage.ToFileTimeUTC(*maxUpdate)
		}
		out[key] = ti
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// masterCacheFresh reports whether the cached map may be returned without a
// database round trip. Caller holds indexMu. Clean entries live for the TTL;
// dirty entries are refreshed after the short write throttle.
func (db *DB) masterCacheFresh(now time.Time) bool {
	if db.master == nil {
		return false
	}
	age := now.Sub(db.masterAt)
	if db.masterDirty {
		return age < masterRefreshInterval
	}
	return age < masterCacheTTL
}

// masterSnapshot returns the bucket index together with the generation that
// produced it. The query runs outside indexMu so a long GROUP BY does not
// block writers; if an invalidation bumps the generation while it runs, the
// stale result is discarded and the query is repeated.
func (db *DB) masterSnapshot(force bool) (map[string]storage.TorrentInfo, uint64) {
	return db.masterSnapshotContext(context.Background(), force)
}

func (db *DB) masterSnapshotContext(ctx context.Context, force bool) (map[string]storage.TorrentInfo, uint64) {
	if ctx == nil {
		ctx = context.Background()
	}
	for {
		if ctx.Err() != nil {
			db.indexMu.Lock()
			m, gen := db.master, db.masterGen
			db.indexMu.Unlock()
			return m, gen
		}
		now := time.Now()
		db.indexMu.Lock()
		if !force && db.masterCacheFresh(now) {
			m, gen := db.master, db.masterGen
			db.indexMu.Unlock()
			return m, gen
		}
		if force && db.master != nil && !db.masterDirty && now.Sub(db.masterAt) < masterCacheTTL {
			m, gen := db.master, db.masterGen
			db.indexMu.Unlock()
			return m, gen
		}
		gen := db.masterGen
		loader := db.masterLoader
		db.indexMu.Unlock()

		if loader == nil {
			loader = func() (map[string]storage.TorrentInfo, error) {
				return db.queryMasterContext(ctx)
			}
		}
		m, err := loader()

		db.indexMu.Lock()
		if db.masterGen != gen {
			db.indexMu.Unlock()
			continue
		}
		if err != nil {
			log.Printf("pgdb: master index refresh failed: %v", err)
			if db.master == nil {
				db.master = map[string]storage.TorrentInfo{}
				db.masterAt = now
			}
			m2, g2 := db.master, db.masterGen
			db.indexMu.Unlock()
			return m2, g2
		}
		db.master = m
		db.masterAt = time.Now()
		db.masterDirty = false
		m2, g2 := db.master, db.masterGen
		db.indexMu.Unlock()
		return m2, g2
	}
}

// masterEntries returns the bucket index, refreshing it when it is stale.
// The returned map is shared and must be treated as read-only.
func (db *DB) masterEntries() map[string]storage.TorrentInfo {
	m, _ := db.masterSnapshot(false)
	return m
}

// MasterEntries returns the bucket index (key → newest update time).
func (db *DB) MasterEntries() map[string]storage.TorrentInfo {
	return db.masterEntries()
}

// MasterEntriesContext is MasterEntries with the search context propagated to
// the index rebuild query, so a cancelled search does not leave a long GROUP BY
// running against PostgreSQL.
func (db *DB) MasterEntriesContext(ctx context.Context) map[string]storage.TorrentInfo {
	m, _ := db.masterSnapshotContext(ctx, false)
	return m
}

// UnorderedMasterEntries lists the buckets in map order.
func (db *DB) UnorderedMasterEntries() []storage.MasterEntry {
	m := db.masterEntries()
	out := make([]storage.MasterEntry, 0, len(m))
	for key, ti := range m {
		out = append(out, storage.MasterEntry{Key: key, Value: ti})
	}
	return out
}

// OrderedMasterEntries lists the buckets by FileTime, then key — the order the
// sync cursor walks them in. Cached, since the page endpoints ask for it on
// every request. The cache carries the master generation it was built from;
// an invalidation during the sort discards the result instead of publishing a
// stale ordering over a newer index.
func (db *DB) OrderedMasterEntries() []storage.MasterEntry {
	now := time.Now()
	db.indexMu.Lock()
	if db.orderedCache != nil && db.orderedGen == db.masterGen && now.Sub(db.orderedAt) < masterCacheTTL {
		c := db.orderedCache
		db.indexMu.Unlock()
		return c
	}
	db.indexMu.Unlock()

	for {
		m, gen := db.masterSnapshot(true)
		out := make([]storage.MasterEntry, 0, len(m))
		for key, ti := range m {
			out = append(out, storage.MasterEntry{Key: key, Value: ti})
		}
		sort.Slice(out, func(i, j int) bool {
			if out[i].Value.FileTime != out[j].Value.FileTime {
				return out[i].Value.FileTime < out[j].Value.FileTime
			}
			return out[i].Key < out[j].Key
		})
		db.indexMu.Lock()
		if db.masterGen != gen {
			db.indexMu.Unlock()
			continue
		}
		db.orderedCache = out
		db.orderedAt = time.Now()
		db.orderedGen = gen
		db.indexMu.Unlock()
		return out
	}
}

// FastDB maps every search alias to the bucket keys that carry it — the
// equivalent of the file backend's alias index. Used by the lostfilm parser.
func (db *DB) FastDB() map[string][]string {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	rows, err := db.pool.Query(ctx, `SELECT DISTINCT bucket_key FROM torrents`)
	if err != nil {
		log.Printf("pgdb: FastDB: %v", err)
		return map[string][]string{}
	}
	defer rows.Close()
	out := map[string][]string{}
	seen := map[string]struct{}{}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			log.Printf("pgdb: FastDB scan: %v", err)
			continue
		}
		sn, so := bucketKeyParts(key)
		for _, alias := range []string{sn, so} {
			if alias == "" {
				continue
			}
			sig := alias + "\x00" + key
			if _, ok := seen[sig]; ok {
				continue
			}
			seen[sig] = struct{}{}
			out[alias] = append(out[alias], key)
		}
	}
	if err := rows.Err(); err != nil {
		log.Printf("pgdb: FastDB rows: %v", err)
	}
	for _, keys := range out {
		sort.Strings(keys)
	}
	return out
}

// LastUpdateDB is the newest update time across the whole store, formatted the
// way /stats renders it (UTC, without a zone suffix).
func (db *DB) LastUpdateDB() string {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var max *time.Time
	if err := db.pool.QueryRow(ctx, `SELECT max(update_time) FROM torrents`).Scan(&max); err != nil || max == nil {
		return "01.01.2000 01:01"
	}
	return max.UTC().Format("02.01.2006 15:04")
}

// RebuildIndexes forces the in-memory index caches to be rebuilt from the
// table. There is nothing to walk on disk — this is the equivalent of the file
// in-memory index rebuild.
func (db *DB) RebuildIndexes() error {
	for {
		db.indexMu.Lock()
		gen := db.masterGen
		db.indexMu.Unlock()
		m, err := db.queryMaster()
		if err != nil {
			return err
		}
		db.indexMu.Lock()
		if db.masterGen != gen {
			db.indexMu.Unlock()
			continue
		}
		db.master = m
		db.masterAt = time.Now()
		db.masterDirty = false
		db.orderedCache = nil
		db.orderedAt = time.Time{}
		db.orderedGen = gen
		db.indexMu.Unlock()
		return nil
	}
}

// MatchingKeys returns the bucket keys whose alias matches one of terms —
// exact aliases first, then prefixes, then interior substrings when partial is
// set. Same policy as the file backend (search keys): exact hits must
// never lose the read budget to fuzzy ones.
//
// A bucket key is "searchName:searchOriginal" and a search alias never
// contains a colon (core.SearchName strips punctuation), so the two halves are
// matched by their position around it: an exact alias is "term:%" or "%:term",
// a prefix on the main alias is "term%". The patterns are handed to LIKE as an
// array, which the pg_trgm GIN index on bucket_key serves directly.
func (db *DB) MatchingKeys(terms []string, partial bool, limit int) map[string]struct{} {
	ctx, cancel := context.WithTimeout(context.Background(), db.GetConfig().SearchTimeout())
	defer cancel()
	return db.MatchingKeysContext(ctx, terms, partial, limit)
}

// MatchingKeysContext is MatchingKeys with a caller context and the configured
// search timeout. LIKE metacharacters in the caller's terms are escaped before
// they become patterns, and the limit is passed as a parameter rather than
// concatenated into SQL.
func (db *DB) MatchingKeysContext(ctx context.Context, terms []string, partial bool, limit int) map[string]struct{} {
	out := map[string]struct{}{}
	clean := normalizeSearchTerms(terms)
	if len(clean) == 0 {
		return out
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, db.GetConfig().SearchTimeout())
	defer cancel()
	if ctx.Err() != nil {
		return out
	}
	if limit < 0 {
		limit = 0
	}
	collect := func(patterns []string) {
		if len(patterns) == 0 || (limit > 0 && len(out) >= limit) || ctx.Err() != nil {
			return
		}
		// Pattern values are bound as parameters; escapeLike turns LIKE
		// metacharacters into backslash escapes, which is PostgreSQL's default
		// LIKE escape character.
		q := `SELECT DISTINCT bucket_key FROM torrents WHERE bucket_key LIKE ANY($1)`
		args := []any{patterns}
		if limit > 0 {
			q += ` LIMIT $2`
			args = append(args, limit)
		}
		rows, err := db.pool.Query(ctx, q, args...)
		if err != nil {
			log.Printf("pgdb: MatchingKeys: %v", err)
			return
		}
		defer rows.Close()
		for rows.Next() {
			var key string
			if err := rows.Scan(&key); err != nil {
				log.Printf("pgdb: MatchingKeys scan: %v", err)
				continue
			}
			if limit > 0 && len(out) >= limit {
				return
			}
			out[key] = struct{}{}
		}
		if err := rows.Err(); err != nil {
			log.Printf("pgdb: MatchingKeys rows: %v", err)
		}
	}

	// Exact aliases: the term is the whole first or the whole second half.
	exact := make([]string, 0, len(clean)*2)
	for _, term := range clean {
		esc := escapeLike(term)
		exact = append(exact, esc+":%", "%:"+esc)
	}
	collect(exact)
	if !partial {
		return out
	}
	// Prefixes of the main alias, then interior substrings (which also covers a
	// prefix of the original-name half, since it follows the colon).
	prefixes := make([]string, 0, len(clean))
	substrings := make([]string, 0, len(clean))
	for _, term := range clean {
		esc := escapeLike(term)
		prefixes = append(prefixes, esc+"%")
		substrings = append(substrings, "%"+esc+"%")
	}
	collect(prefixes)
	collect(substrings)
	return out
}

const maxSearchTermRunes = 512

func normalizeSearchTerms(terms []string) []string {
	clean := make([]string, 0, len(terms))
	for _, t := range terms {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		if len(t) > maxSearchTermRunes {
			r := []rune(t)
			if len(r) > maxSearchTermRunes {
				t = string(r[:maxSearchTermRunes])
			}
		}
		if t != "" {
			clean = append(clean, t)
		}
	}
	return clean
}

// likePatterns builds the escaped LIKE patterns for terms. Kept as a helper so
// escaping is testable without a live PostgreSQL connection.
func likePatterns(terms []string, partial bool) []string {
	clean := normalizeSearchTerms(terms)
	exact := make([]string, 0, len(clean)*2)
	prefixes := make([]string, 0, len(clean))
	substrings := make([]string, 0, len(clean))
	for _, term := range clean {
		esc := escapeLike(term)
		exact = append(exact, esc+":%", "%:"+esc)
		if partial {
			prefixes = append(prefixes, esc+"%")
			substrings = append(substrings, "%"+esc+"%")
		}
	}
	out := exact
	if partial {
		out = append(out, prefixes...)
		out = append(out, substrings...)
	}
	return out
}

func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}
