package filedb

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// StorageStats is the database card of the stats page: how much is stored and
// how much room it takes. Each backend answers from what it has — PostgreSQL
// from its own catalogues (pg_database_size, per-table sizes, per-tracker
// counts), the file store from the index in memory and a walk of Data/fdb.
type StorageStats struct {
	Backend  string `json:"backend"`            // "postgresql" | "files"
	Version  string `json:"version,omitempty"`  // backend version, postgres only
	Database string `json:"database,omitempty"` // database name, postgres only

	Torrents int64 `json:"torrents"`          // unique releases (infohashes)
	Sources  int64 `json:"sources,omitempty"` // tracker rows, one per release and tracker
	Buckets  int64 `json:"buckets,omitempty"` // bucket files, file store only

	Bytes      int64 `json:"bytes"`                // everything the store occupies on disk
	TableBytes int64 `json:"tableBytes,omitempty"` // heap only
	IndexBytes int64 `json:"indexBytes,omitempty"` // indexes only

	Tables   []StorageTable   `json:"tables,omitempty"`
	Trackers []StorageTracker `json:"trackers,omitempty"`

	Newest      string `json:"newest,omitempty"` // freshest record
	Oldest      string `json:"oldest,omitempty"`
	CollectedAt string `json:"collectedAt"`
}

// StorageTable is one relation of the store: how many rows and how much room,
// with the index share broken out because a trigram index is usually the
// bigger half of a search table.
type StorageTable struct {
	Name       string `json:"name"`
	Rows       int64  `json:"rows"`
	Bytes      int64  `json:"bytes"`
	TableBytes int64  `json:"tableBytes"`
	IndexBytes int64  `json:"indexBytes"`
}

// StorageTracker is how many releases one tracker contributed.
type StorageTracker struct {
	Tracker  string `json:"tracker"`
	Torrents int64  `json:"torrents"`
}

// StatsSource is implemented by the stores that can report their own size. It
// is deliberately not part of Storage: a backend that cannot count itself
// simply does not implement it, and the endpoint then answers with the backend
// name alone.
type StatsSource interface {
	StorageStats(ctx context.Context) (StorageStats, error)
}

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
