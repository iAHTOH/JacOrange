package filedb

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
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

// StatsByTracker is the file backend's answer to the per-tracker summary:
// walk the master index and count the rows of that tracker in each bucket.
// The PostgreSQL backend answers the same question with a GROUP BY.
func (db *DB) StatsByTracker(ctx context.Context, tracker string) (TrackerStats, error) {
	tracker = strings.TrimSpace(tracker)
	out := TrackerStats{Tracker: tracker, Keys: []string{}}
	if tracker == "" {
		return out, nil
	}
	for _, item := range db.UnorderedMasterEntries() {
		if err := ctx.Err(); err != nil {
			return TrackerStats{}, fmt.Errorf("filedb: stats by tracker: %w", err)
		}
		bucket, err := db.OpenReadNoCache(item.Key)
		if err != nil {
			continue
		}
		has := false
		for _, t := range bucket {
			if !strings.EqualFold(strings.TrimSpace(asString(t["trackerName"])), tracker) {
				continue
			}
			has = true
			out.Total++
			if strings.TrimSpace(asString(t["magnet"])) != "" {
				out.WithMagnet++
			}
		}
		if has && item.Key != "" {
			out.Keys = append(out.Keys, item.Key)
		}
	}
	sort.Strings(out.Keys)
	out.WithoutMagnet = out.Total - out.WithMagnet
	out.KeysCount = len(out.Keys)
	return out, nil
}
