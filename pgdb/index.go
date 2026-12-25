package pgdb

import (
	"context"
	"log"
	"sort"
	"strconv"
	"strings"
	"time"

	"jacorange/storage"
)

// masterRefreshInterval bounds how often the in-memory bucket index is rebuilt
// while writes are streaming in. MasterEntries is called by search and by
// /stats, and a parse cycle saves hundreds of buckets; rebuilding the index per
// save would turn the GROUP BY below into a hot spot.
const masterRefreshInterval = 2 * time.Second

func (db *DB) invalidateMaster() {
	db.masterMu.Lock()
	db.masterDirty = true
	db.masterMu.Unlock()
	db.orderedMu.Lock()
	db.orderedDirty = true
	db.orderedMu.Unlock()
}

// queryMaster builds the bucket index straight from the table: one entry per
// bucket key, carrying its newest update time. The btree on bucket_key makes
// this an index-only scan.
func (db *DB) queryMaster() (map[string]storage.TorrentInfo, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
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
	return out, rows.Err()
}

// masterEntries returns the bucket index, refreshing it when a write happened
// since the last build (at most once per masterRefreshInterval). The returned
// map is shared and must be treated as read-only.
func (db *DB) masterEntries() map[string]storage.TorrentInfo {
	db.masterMu.RLock()
	if db.master != nil && (!db.masterDirty || time.Since(db.masterAt) < masterRefreshInterval) {
		m := db.master
		db.masterMu.RUnlock()
		return m
	}
	db.masterMu.RUnlock()

	db.masterMu.Lock()
	defer db.masterMu.Unlock()
	if db.master != nil && (!db.masterDirty || time.Since(db.masterAt) < masterRefreshInterval) {
		return db.master
	}
	m, err := db.queryMaster()
	if err != nil {
		log.Printf("pgdb: master index refresh failed: %v", err)
		if db.master == nil {
			db.master = map[string]storage.TorrentInfo{}
		}
		return db.master
	}
	db.master = m
	db.masterAt = time.Now()
	db.masterDirty = false
	return db.master
}

// MasterEntries returns the bucket index (key → newest update time).
func (db *DB) MasterEntries() map[string]storage.TorrentInfo {
	return db.masterEntries()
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
// every request.
func (db *DB) OrderedMasterEntries() []storage.MasterEntry {
	db.orderedMu.RLock()
	if db.orderedCache != nil && !db.orderedDirty {
		c := db.orderedCache
		db.orderedMu.RUnlock()
		return c
	}
	db.orderedMu.RUnlock()

	out := db.UnorderedMasterEntries()
	sort.Slice(out, func(i, j int) bool {
		if out[i].Value.FileTime != out[j].Value.FileTime {
			return out[i].Value.FileTime < out[j].Value.FileTime
		}
		return out[i].Key < out[j].Key
	})
	db.orderedMu.Lock()
	db.orderedCache = out
	db.orderedDirty = false
	db.orderedMu.Unlock()
	return out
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
// backend's masterDb rebuild.
func (db *DB) RebuildIndexes() error {
	m, err := db.queryMaster()
	if err != nil {
		return err
	}
	db.masterMu.Lock()
	db.master = m
	db.masterAt = time.Now()
	db.masterDirty = false
	db.masterMu.Unlock()
	db.orderedMu.Lock()
	db.orderedDirty = true
	db.orderedCache = nil
	db.orderedMu.Unlock()
	return nil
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
	out := map[string]struct{}{}
	clean := make([]string, 0, len(terms))
	for _, t := range terms {
		if t = strings.TrimSpace(t); t != "" {
			clean = append(clean, t)
		}
	}
	if len(clean) == 0 {
		return out
	}
	collect := func(patterns []string) {
		if len(patterns) == 0 || (limit > 0 && len(out) >= limit) {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		q := `SELECT DISTINCT bucket_key FROM torrents WHERE bucket_key LIKE ANY($1)`
		if limit > 0 {
			q += ` LIMIT ` + strconv.Itoa(limit)
		}
		rows, err := db.pool.Query(ctx, q, patterns)
		if err != nil {
			log.Printf("pgdb: MatchingKeys: %v", err)
			return
		}
		defer rows.Close()
		for rows.Next() {
			var key string
			if err := rows.Scan(&key); err != nil {
				continue
			}
			if limit > 0 && len(out) >= limit {
				return
			}
			out[key] = struct{}{}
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

func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}
