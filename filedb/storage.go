package filedb

import (
	"jacorange/storage"
)

// Storage — исторический контракт файлового и PostgreSQL-бэкендов:
// общая часть (storage.Store) плюс чисто файловые операции, которые
// останутся только у файлового бэкенда до его удаления.
type Storage interface {
	storage.Store

	// --- persistence / lifecycle (только файловый бэкенд) ---
	SaveChangesToFile() error
	SaveChangesToFileNow() error
	FlushDirtyBuckets() int
	DirtyCount() int
	EvictCache(take int) int
	CloseFdbLog()

	// --- maintenance / diagnostics (только файловый бэкенд) ---
	SnapshotsForKey(key string) []SnapshotCandidate
	RestoreBucketFromSnapshot(key, date string) (SnapshotCandidate, error)
	UnreadableKeys() []string
	RestoreAllUnreadable(date string) []BucketRestoreOutcome
}

// DataDirPath exposes the Data directory through the Storage interface.
func (db *DB) DataDirPath() string { return db.DataDir }

// MatchingKeys is the exported form of matchingShardKeys, used by BucketSource.
func (db *DB) MatchingKeys(terms []string, partial bool, limit int) map[string]struct{} {
	return db.matchingShardKeys(terms, partial, limit)
}

// Compile-time proofs that the stores implement the contracts.
var (
	_ storage.Store        = (*DB)(nil)
	_ storage.BucketSource = (*DB)(nil)
	_ Storage              = (*DB)(nil)
)
