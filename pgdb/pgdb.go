// Package pgdb is the PostgreSQL backend for jacred's torrent store.
//
// It implements filedb.Storage, so the HTTP API, the Torznab/Jackett
// endpoints, the parsers and the background jobs work unchanged regardless of
// which backend is configured (`postgres.enable` in init.yaml).
//
// Design notes
//
// The file store groups torrents into *buckets* keyed by
// "searchName:searchOriginal" (see core.NameToHash). Every parser loads a
// bucket, merges incoming records into it (filedb.MergeTorrent — per-field
// comparison, tracker-ID dedup) and writes the whole bucket back. This package
// keeps that contract exactly: a bucket is a set of rows sharing `bucket_key`,
// OpenRead(key) is a SELECT over that key and SaveBucket(key, bucket) is one
// transaction that upserts every record (ON CONFLICT (url)) and drops the rows
// that are no longer part of the bucket.
//
// Keeping bucket granularity is what makes the PG backend safe to introduce:
// none of the merge/dedup/search logic is reimplemented, it is shared with the
// file backend through filedb's *With functions (see filedb/storage.go).
package pgdb

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"jacred/app"
	"jacred/core"
	"jacred/filedb"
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

	// master cache: bucket_key → TorrentInfo, rebuilt lazily after a write.
	masterMu    sync.RWMutex
	master      map[string]filedb.TorrentInfo
	masterAt    time.Time
	masterDirty bool

	// ordered cache: same rows sorted by FileTime (sync cursor order).
	orderedMu    sync.RWMutex
	orderedCache []filedb.MasterEntry
	orderedDirty bool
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
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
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
