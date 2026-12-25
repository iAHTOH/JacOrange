package server

import (
	"errors"

	"jacorange/filedb"
)

// fileStore возвращает файловый бэкенд, если Server.DB — это он.
// PostgreSQL реализует только storage.Store, поэтому чисто файловые
// операции для него безопасно пропускаются/отвечают пустым результатом.
func fileStore(db filedb.Storage) (filedb.FileStore, bool) {
	f, ok := db.(filedb.FileStore)
	return f, ok
}

func saveDBChangesNow(db filedb.Storage) error {
	if f, ok := fileStore(db); ok {
		return f.SaveChangesToFileNow()
	}
	return nil
}

func dbSnapshotsForKey(db filedb.Storage, key string) []filedb.SnapshotCandidate {
	if f, ok := fileStore(db); ok {
		return f.SnapshotsForKey(key)
	}
	return []filedb.SnapshotCandidate{}
}

func dbRestoreBucketFromSnapshot(db filedb.Storage, key, date string) (filedb.SnapshotCandidate, error) {
	if f, ok := fileStore(db); ok {
		return f.RestoreBucketFromSnapshot(key, date)
	}
	return filedb.SnapshotCandidate{}, errors.New("pgdb: snapshot restore is file-backend only")
}

func dbUnreadableKeys(db filedb.Storage) []string {
	if f, ok := fileStore(db); ok {
		return f.UnreadableKeys()
	}
	return []string{}
}

func dbRestoreAllUnreadable(db filedb.Storage, date string) []filedb.BucketRestoreOutcome {
	if f, ok := fileStore(db); ok {
		return f.RestoreAllUnreadable(date)
	}
	return []filedb.BucketRestoreOutcome{}
}
