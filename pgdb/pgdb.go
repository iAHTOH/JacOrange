// Package pgdb is the PostgreSQL backend for jacorange's torrent store.
//
// It implements filedb.Storage, so the HTTP API, the Torznab/Jackett
// endpoints, the parsers and the background jobs work unchanged regardless of
// which backend is configured (`postgres.enable` in init.yaml).
//
// # Design notes
//
// The schema is keyed by info-hash (`jacorange_torrents.btih`, 20 bytes). An info-hash is
// the one identifier every source agrees on, which is what makes dedup a
// property of the data rather than of a code path: a torrent a second tracker
// also carries does not get a second row, it gets a second row in
// `jacorange_torrent_sources` and its announce list grows. The DHT spider and the BEP 44
// federation (internal/p2p) write the same table.
//
// Search aliases ("searchName:searchOriginal", see core.NameToHash) survive as
// the (search_name, search_orig_name) pair — the bucket-file *key*, not the
// identity. OpenRead(key) returns the torrents filed under that pair, one
// record per tracker url, and SaveBucket(key, bucket) upserts every record of
// the map and drops the rows that left the bucket. That is the contract the
// parsers and filedb's shared search code were written against, and it is kept
// exactly, so nothing in them has to know which backend is configured.
package pgdb

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"jacorange/app"
	"jacorange/core"
	"jacorange/filedb"
)

// DB is a PostgreSQL-backed filedb.Storage.
type DB struct {
	cfgMu   sync.RWMutex
	cfg     app.Config
	dataDir string
	pool    *pgxpool.Pool

	// keyShards serializes writers per bucket key inside this process, like
	// filedb.DB.lockKey. A fixed shard pool keeps the table from growing.
	keyShards [256]sync.Mutex

	// master cache: bucket key → TorrentInfo, rebuilt lazily after a write.
	masterMu    sync.RWMutex
	master      map[string]filedb.TorrentInfo
	masterAt    time.Time
	masterDirty bool

	// ordered cache: same rows sorted by FileTime (sync cursor order).
	orderedMu    sync.RWMutex
	orderedCache []filedb.MasterEntry
	orderedDirty bool

	// peerHint returns the live P2P node's external address, or "" when the
	// node is off. Set once at startup by main; nil is a valid "no node".
	peerHintMu sync.RWMutex
	peerHint   func() string
}

// SetPeerHint installs the source of the x.pe= address put into the magnets
// served to clients. The live value is what the DHT sees, which is not known
// when the config is read and may change after a router reboot — a stale
// external_addr from init.yaml would poison every magnet.
func (db *DB) SetPeerHint(fn func() string) {
	db.peerHintMu.Lock()
	db.peerHint = fn
	db.peerHintMu.Unlock()
}

// New connects to PostgreSQL, runs the schema migrations and returns a ready
// store. dataDir is only used for auxiliary files that stay on disk (parser
// task files, logs, tracks).
func New(cfg app.Config, dataDir string) (*DB, error) {
	dsn := cfg.Postgres.DSN
	if dsn == "" {
		return nil, fmt.Errorf("pgdb: postgres.dsn is empty")
	}
	poolCfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("pgdb: parse dsn: %w", err)
	}
	if cfg.Postgres.MaxConns > 0 {
		poolCfg.MaxConns = int32(cfg.Postgres.MaxConns)
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), poolCfg)
	if err != nil {
		return nil, fmt.Errorf("pgdb: connect: %w", err)
	}
	db := &DB{
		cfg:     cfg,
		dataDir: dataDir,
		pool:    pool,
		master:  map[string]filedb.TorrentInfo{},
	}
	// The budget covers the one-off conversion of a pre-btih table: 400k rows
	// take minutes, and cutting it off halfway leaves the schema upgraded and
	// the rows unconverted. The DDL part keeps its own, much shorter deadline
	// inside migrate.
	ctx, cancel := context.WithTimeout(context.Background(), legacyMigrateTimeout)
	defer cancel()
	if err := db.migrate(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	if err := db.RebuildIndexes(); err != nil {
		pool.Close()
		return nil, err
	}
	log.Printf("pgdb: connected (max_conns=%d)", poolCfg.MaxConns)
	return db, nil
}

// legacyMigrateTimeout is how long the startup migration may take when it has
// to convert a pre-btih `torrents` table row by row.
const legacyMigrateTimeout = 30 * time.Minute

// Close releases the connection pool.
func (db *DB) Close() {
	if db.pool != nil {
		db.pool.Close()
	}
}

// Pool exposes the underlying pool (used by tests and diagnostics).
func (db *DB) Pool() *pgxpool.Pool { return db.pool }

// SetConfig atomically replaces the config.
func (db *DB) SetConfig(cfg app.Config) {
	db.cfgMu.Lock()
	db.cfg = cfg
	db.cfgMu.Unlock()
}

// GetConfig returns a copy of the current config.
func (db *DB) GetConfig() app.Config {
	db.cfgMu.RLock()
	c := db.cfg
	db.cfgMu.RUnlock()
	return c
}

// DataDirPath is the Data directory (parser task files, logs, tracks).
func (db *DB) DataDirPath() string { return db.dataDir }

// KeyDb mirrors filedb: the bucket key and the dedup grouping of a title.
func (db *DB) KeyDb(name, original string) string { return core.NameToHash(name, original) }

// lockKey returns the shard mutex for a bucket key.
func (db *DB) lockKey(key string) *sync.Mutex {
	var h uint32 = 2166136261
	for i := 0; i < len(key); i++ {
		h ^= uint32(key[i])
		h *= 16777619
	}
	return &db.keyShards[h%uint32(len(db.keyShards))]
}

// Compile-time proof that the PostgreSQL store implements the contract.
var _ filedb.Storage = (*DB)(nil)
