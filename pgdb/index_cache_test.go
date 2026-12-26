package pgdb

import (
	"sync/atomic"
	"testing"
	"time"

	"jacorange/storage"
)

func testMasterMap(keys ...string) map[string]storage.TorrentInfo {
	out := make(map[string]storage.TorrentInfo, len(keys))
	for i, k := range keys {
		now := time.Unix(int64(1000+i), 0).UTC()
		out[k] = storage.TorrentInfo{UpdateTime: now, FileTime: storage.ToFileTimeUTC(now)}
	}
	return out
}

func TestMasterCacheExpiresAfterTTL(t *testing.T) {
	db := &DB{
		master:    testMasterMap("old:old"),
		masterAt:  time.Now().Add(-masterCacheTTL - time.Second),
		masterGen: 1,
	}
	var calls atomic.Int32
	db.masterLoader = func() (map[string]storage.TorrentInfo, error) {
		calls.Add(1)
		return testMasterMap("new:new"), nil
	}
	got := db.masterEntries()
	if _, ok := got["new:new"]; !ok {
		t.Fatalf("stale cache survived TTL: %+v", got)
	}
	if calls.Load() != 1 {
		t.Fatalf("loader calls = %d, want 1", calls.Load())
	}
	db.masterEntries()
	if calls.Load() != 1 {
		t.Fatalf("fresh cache was reloaded: calls = %d", calls.Load())
	}
}

func TestMasterCacheDiscardsSnapshotInvalidatedDuringLoad(t *testing.T) {
	db := &DB{
		master:    testMasterMap("old:old"),
		masterAt:  time.Now().Add(-masterCacheTTL - time.Second),
		masterGen: 1,
	}
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	db.masterLoader = func() (map[string]storage.TorrentInfo, error) {
		n := calls.Add(1)
		if n == 1 {
			close(started)
			<-release
			return testMasterMap("stale:stale"), nil
		}
		return testMasterMap("fresh:fresh"), nil
	}
	done := make(chan map[string]storage.TorrentInfo, 1)
	go func() { done <- db.masterEntries() }()
	<-started
	// A writer commits and invalidates while the slow loader is still running.
	db.invalidateMaster()
	close(release)
	got := <-done
	if _, ok := got["fresh:fresh"]; !ok {
		t.Fatalf("invalidated snapshot won the race: %+v", got)
	}
	if _, stale := got["stale:stale"]; stale {
		t.Fatalf("stale snapshot was published: %+v", got)
	}
	if calls.Load() < 2 {
		t.Fatalf("loader calls = %d, want a retry after invalidation", calls.Load())
	}
}

func TestOrderedCacheRefreshesAfterInvalidation(t *testing.T) {
	db := &DB{
		master:    testMasterMap("a:a", "b:b"),
		masterAt:  time.Now(),
		masterGen: 1,
	}
	var current atomic.Value
	current.Store(testMasterMap("a:a", "b:b"))
	db.masterLoader = func() (map[string]storage.TorrentInfo, error) {
		return current.Load().(map[string]storage.TorrentInfo), nil
	}
	if got := db.OrderedMasterEntries(); len(got) != 2 || got[0].Key != "a:a" {
		t.Fatalf("initial ordered cache = %+v", got)
	}
	// New write invalidates both caches; OrderedMasterEntries must not serve
	// the old ordering and must pick up the fresh snapshot right away.
	current.Store(testMasterMap("c:c"))
	db.invalidateMaster()
	got := db.OrderedMasterEntries()
	if len(got) != 1 || got[0].Key != "c:c" {
		t.Fatalf("ordered cache served stale data after invalidation: %+v", got)
	}
}
