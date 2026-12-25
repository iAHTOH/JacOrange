package filedb

import (
	"context"
	"time"

	"jacorange/app"
)

// Storage is the storage contract the rest of the application (HTTP handlers,
// Torznab/Jackett endpoints, parsers, background jobs, tracks analyzer) is
// written against. Two implementations exist:
//
//   - *DB        — the historical bucket-file store (Data/fdb/*.gz + masterDb.bz)
//   - *pgdb.DB   — PostgreSQL backend (jacorange/pgdb)
//
// Keeping callers on this interface means a deployment can switch the backend
// with one config flag (`postgres.enable`) and no code path is duplicated:
// merge, dedup and search logic is shared (see BucketSource below) and only
// the persistence layer differs.
type Storage interface {
	// --- configuration ---
	GetConfig() app.Config
	SetConfig(cfg app.Config)
	// DataDirPath is the Data directory the store keeps its auxiliary files in.
	// (A method, not a field, so that non-file backends can answer it too.)
	DataDirPath() string

	// --- buckets ---
	// KeyDb builds the bucket key (also the dedup grouping) for a title.
	KeyDb(name, original string) string
	OpenRead(key string) (map[string]TorrentDetails, error)
	OpenReadOrEmpty(key string) (map[string]TorrentDetails, error)
	OpenReadNoCache(key string) (map[string]TorrentDetails, error)
	OpenReadOrEmptyLocked(key string) (map[string]TorrentDetails, func(), error)
	SaveBucket(key string, bucket map[string]TorrentDetails, updatedAt time.Time) error
	SaveBucketUnlocked(key string, bucket map[string]TorrentDetails, updatedAt time.Time) error

	// --- index ---
	MasterEntries() map[string]TorrentInfo
	UnorderedMasterEntries() []MasterEntry
	OrderedMasterEntries() []MasterEntry
	FastDB() map[string][]string
	LastUpdateDB() string
	RebuildIndexes() error
	RemoveKeyFromMasterDb(key string)

	// --- search ---
	Search(query, title, titleOriginal string, year, isSerial int) ([]TorrentDetails, error)
	JackettSearch(p SearchParams) (JackettResult, error)
	TorrentsSearch(p TorrentsParams) ([]TorrentDetails, error)
	Qualitys(name, originalname, typ string, page, take int) (map[string]map[int]QualityRowJSON, error)
	// FindTorrentKeyByMagnet locates the bucket holding a torrent by its magnet
	// link (or by the info-hash inside it) — the tracks analyzer needs it.
	FindTorrentKeyByMagnet(magnet string) string
	// UpdateTorrentFfprobeInfo stores the analyzer's ffprobe verdict on a record.
	UpdateTorrentFfprobeInfo(torrentKey, magnet string, ffprobeTryingData int, ffprobe any, languages []string) error

	// --- persistence / lifecycle ---
	SaveChangesToFile() error
	SaveChangesToFileNow() error
	FlushDirtyBuckets() int
	DirtyCount() int
	RunBackgroundJobs(ctx context.Context)
	EvictCache(take int) int
	CloseFdbLog()
	MigrateTorrentToNewKey(t TorrentDetails, newKey string) error

	// --- maintenance / diagnostics ---
	SnapshotsForKey(key string) []SnapshotCandidate
	RestoreBucketFromSnapshot(key, date string) (SnapshotCandidate, error)
	UnreadableKeys() []string
	RestoreAllUnreadable(date string) []BucketRestoreOutcome
	FindCorrupt(sampleSize int) map[string]any
	FindDuplicateKeys(tracker string, excludeNumeric bool) map[string]any
	FindEmptySearchFields(sampleSize int) map[string]any
	RemoveNullValues() (int, int, error)
}

// BucketSource is the minimal read surface the shared search algorithms
// (SearchWith, JackettSearchWith, TorrentsSearchWith, QualitysWith) need.
// Every Storage implementation satisfies it.
type BucketSource interface {
	GetConfig() app.Config
	OpenRead(key string) (map[string]TorrentDetails, error)
	MasterEntries() map[string]TorrentInfo
	// MatchingKeys returns the bucket keys whose alias (a ":"-separated part of
	// the key, i.e. SearchName(name) / SearchName(originalname)) matches one of
	// terms. Exact alias matches always come first; when partial is true the
	// result is extended with prefix, then substring matches, bounded by limit
	// (0 = unbounded).
	MatchingKeys(terms []string, partial bool, limit int) map[string]struct{}
}

// DataDirPath exposes the Data directory through the Storage interface.
func (db *DB) DataDirPath() string { return db.DataDir }

// MatchingKeys is the exported form of matchingShardKeys, used by BucketSource.
func (db *DB) MatchingKeys(terms []string, partial bool, limit int) map[string]struct{} {
	return db.matchingShardKeys(terms, partial, limit)
}

// Compile-time proof that the file-backed store implements the contract.
var _ Storage = (*DB)(nil)
