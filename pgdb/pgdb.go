// Package pgdb is the PostgreSQL backend for jacorange's torrent store.
//
// It implements storage.Store, so the HTTP API, the Torznab/Jackett
// endpoints, the parsers and the background jobs share one storage contract.
//
// # Design notes
//
// The schema is a flat `torrents` table, one row per tracker posting of a
// release: `id` is md5(url), `url` (UNIQUE) is the posting's identity and the
// key the ON CONFLICT clause dedups on, and a release two trackers carry is two
// rows. Three columns exist on top of the brief because the engine needs them:
//
//   - bucket_key — "searchName:searchOriginal" (core.NameToHash), the key the
//     parsers file a release under;
//   - btih — the info-hash decoded from the magnet, what the DHT spider and the
//     BEP 44 federation (internal/p2p) key on;
//   - seq_id — the federation's publication cursor, moving only when a row's
//     content changed.
//
// Search aliases survive as bucket_key, and the *bucket* contract of the
// bucket-file backend is kept on the read and write paths: OpenRead(key)
// returns the rows filed under the key, one record per topic url, and
// SaveBucket(key, bucket) upserts every record and drops the rows that left the
// bucket. That is what the parsers and shared search code were written
// against, so nothing in them has to know which backend is configured.
//
// The schema is created (and an installation still on the older info-hash
// schema converted) at startup — see migrate.go.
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
	"jacorange/storage"
)

// DB is a PostgreSQL-backed storage.Store.
type DB struct {
	cfgMu   sync.RWMutex
	cfg     app.Config
	dataDir string
	pool    *pgxpool.Pool

	// keyShards serializes writers per bucket key inside this process, like
	// the file backend's lockKey (kept for the bucket contract). A fixed shard pool keeps
	// the table from growing.
	keyShards [256]sync.Mutex

	// index cache: bucket key → TorrentInfo plus the same rows sorted by
	// FileTime (sync cursor order). One lock guards both caches and their
	// generation counter so an invalidation racing a slow query can never be
	// overwritten by the older snapshot.
	indexMu      sync.Mutex
	master       map[string]storage.TorrentInfo
	masterAt     time.Time
	masterDirty  bool
	masterGen    uint64
	masterLoader func() (map[string]storage.TorrentInfo, error) // test seam; nil = queryMaster
	orderedCache []storage.MasterEntry
	orderedAt    time.Time
	orderedGen   uint64

	// migration state: any pg_trgm/GIN/ANALYZE failure is recorded instead of
	// being swallowed, and surfaces through health/diagnostics.
	migrationMu sync.RWMutex
	migration   MigrationStatus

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

// Open connects to PostgreSQL, verifies the connection, runs the schema
// migrations and returns a ready store. dataDir is only used for auxiliary
// files that stay on disk (parser task files, logs, tracks). PostgreSQL is the
// only storage backend, so an empty DSN or an unreachable server is a startup
// error with a clear diagnostic.
func Open(cfg app.Config, dataDir string) (*DB, error) {
	dsn := cfg.Postgres.DSN
	if dsn == "" {
		return nil, fmt.Errorf("pgdb: postgres.dsn is empty — PostgreSQL connection is required")
	}
	poolCfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("pgdb: parse postgres.dsn: %w", err)
	}
	if cfg.Postgres.MaxConns > 0 {
		poolCfg.MaxConns = int32(cfg.Postgres.MaxConns)
	}
	// Keep one warm connection so the first request after an idle spell does
	// not pay a TCP+TLS/auth handshake, and recycle connections on a bounded
	// schedule so a PG failover or credential rotation is picked up.
	poolCfg.MinConns = 1
	if poolCfg.MaxConns < poolCfg.MinConns {
		poolCfg.MinConns = poolCfg.MaxConns
	}
	poolCfg.MaxConnLifetime = time.Hour
	poolCfg.MaxConnIdleTime = 30 * time.Minute
	poolCfg.HealthCheckPeriod = time.Minute
	pool, err := pgxpool.NewWithConfig(context.Background(), poolCfg)
	if err != nil {
		return nil, fmt.Errorf("pgdb: create PostgreSQL pool: %w", err)
	}
	pingCtx, cancelPing := context.WithTimeout(context.Background(), 10*time.Second)
	err = pool.Ping(pingCtx)
	cancelPing()
	if err != nil {
		pool.Close()
		return nil, fmt.Errorf("pgdb: connect to PostgreSQL: %w", err)
	}
	db := &DB{
		cfg:     cfg,
		dataDir: dataDir,
		pool:    pool,
		master:  map[string]storage.TorrentInfo{},
	}
	// The budget covers the one-off conversion of a table in the older
	// info-hash schema: 400k rows take minutes, and cutting it off halfway
	// leaves the schema upgraded and the rows unconverted. The DDL part keeps
	// its own, much shorter deadline inside migrate.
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

// New is kept as a compatibility wrapper around Open.
func New(cfg app.Config, dataDir string) (*DB, error) {
	return Open(cfg, dataDir)
}

// legacyMigrateTimeout is how long the startup migration may take when it has
// to convert an older schema into the flat torrents table.
const legacyMigrateTimeout = 30 * time.Minute

// Close releases the connection pool.
func (db *DB) Close() {
	if db.pool != nil {
		db.pool.Close()
	}
}

// Pool exposes the underlying pool (used by tests and diagnostics).
func (db *DB) Pool() *pgxpool.Pool { return db.pool }

// SetConfig atomically replaces the config with a deep copy.
func (db *DB) SetConfig(cfg app.Config) {
	cfg = app.CloneConfig(cfg)
	db.cfgMu.Lock()
	db.cfg = cfg
	db.cfgMu.Unlock()
}

// GetConfig returns a deep copy of the current config.
func (db *DB) GetConfig() app.Config {
	db.cfgMu.RLock()
	c := db.cfg
	db.cfgMu.RUnlock()
	return app.CloneConfig(c)
}

// DataDirPath is the Data directory (parser task files, logs, tracks).
func (db *DB) DataDirPath() string { return db.dataDir }

// KeyDb mirrors the bucket-key helper: the bucket key and the dedup grouping
// of a title.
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

// Compile-time proof that the PostgreSQL store implements the contracts.
var (
	_ storage.Store        = (*DB)(nil)
	_ storage.BucketSource = (*DB)(nil)
	_ storage.StatsSource  = (*DB)(nil)
)
