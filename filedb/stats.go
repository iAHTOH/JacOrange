package filedb

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

var _ StatsSource = (*DB)(nil)

// StorageStats is the file store's answer: the index gives the counts, the
// bucket directory gives the weight. The walk touches one file per bucket
// (131k on a live box), which is why the server caches the result.
func (db *DB) StorageStats(ctx context.Context) (StorageStats, error) {
	out := StorageStats{Backend: "files", CollectedAt: time.Now().UTC().Format(time.RFC3339)}

	entries := db.UnorderedMasterEntries()
	out.Torrents = int64(len(entries))
	out.Buckets = int64(len(entries))

	root := filepath.Join(db.DataDir, "fdb")
	var bytes int64
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			// A bucket that vanished under us must not fail the whole count.
			if path == root {
				return err
			}
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		bytes += info.Size()
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		return StorageStats{}, err
	}
	out.Bytes = bytes

	// masterDb.bz is the index the store rebuilds from the buckets: it is part
	// of what the file backend occupies and has no PostgreSQL counterpart.
	if info, err := os.Stat(filepath.Join(db.DataDir, "masterDb.bz")); err == nil {
		out.Bytes += info.Size()
	}
	return out, nil
}
