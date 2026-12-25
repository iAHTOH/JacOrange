package filedb

import (
	"jacorange/storage"
)

// Storage — общий контракт хранилища. Историческое имя сохранено для
// совместимости, пока парсеры и сервер не переведены на storage напрямую.
type Storage = storage.Store

// FileStore — операции, которые есть только у файлового бэкенда:
// сохранение masterDb, кэш bucket-ов, снапшоты и восстановление.
type FileStore interface {
	storage.Store

	// --- persistence / lifecycle ---
	SaveChangesToFile() error
	SaveChangesToFileNow() error
	FlushDirtyBuckets() int
	DirtyCount() int
	EvictCache(take int) int
	CloseFdbLog()

	// --- maintenance / diagnostics ---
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
	_ storage.StatsSource  = (*DB)(nil)
	_ FileStore            = (*DB)(nil)
	_ Storage              = (*DB)(nil)
)
