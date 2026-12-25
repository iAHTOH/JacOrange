package server

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"jacorange/app"
	"jacorange/storage"
)

// countingStore is a Storage whose only real method is StorageStats: it counts
// how many times the card was actually recomputed, which is what the cache
// test needs to see. The embedded interface is nil — any other call would
// panic, and the handler must not make one.
type countingStore struct {
	storage.Store
	calls atomic.Int32
	err   error
}

func (c *countingStore) StorageStats(ctx context.Context) (storage.StorageStats, error) {
	c.calls.Add(1)
	if c.err != nil {
		return storage.StorageStats{}, c.err
	}
	return storage.StorageStats{
		Backend:    "postgresql",
		Version:    "18.0",
		Database:   "jacorange",
		Torrents:   410875,
		Sources:    428385,
		Bytes:      829_000_000,
		IndexBytes: 512_000_000,
		Tables: []storage.StorageTable{
			{Name: "torrents", Rows: 410875, Bytes: 700_000_000, TableBytes: 300_000_000, IndexBytes: 400_000_000},
			{Name: "torrent_sources", Rows: 428385, Bytes: 129_000_000, TableBytes: 100_000_000, IndexBytes: 29_000_000},
		},
		Trackers: []storage.StorageTracker{
			{Tracker: "rutor", Torrents: 361597},
			{Tracker: "nnmclub", Torrents: 51596},
		},
	}, nil
}

func dbStatsServer(store *countingStore) *Server {
	return &Server{
		Config: app.Config{Postgres: app.PostgresSettings{Enable: true}},
		DB:     store,
	}
}

// The card must answer with the storage's own numbers and must not recompute
// them on every poll: the page refreshes on its own, and a count(*) over 400k
// rows per poll is a load nobody asked for.
func TestStatsDBIsCachedForAMinute(t *testing.T) {
	store := &countingStore{}
	s := dbStatsServer(store)

	for i := 0; i < 3; i++ {
		rec := httptest.NewRecorder()
		s.handleStatsDB(rec, httptest.NewRequest("GET", "/stats/db", nil))
		if rec.Code != 200 {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
		var got storage.StorageStats
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode: %v (%s)", err, rec.Body.String())
		}
		if got.Torrents != 410875 || got.Sources != 428385 || got.Bytes != 829_000_000 {
			t.Fatalf("numbers did not survive the round trip: %+v", got)
		}
		if len(got.Tables) != 2 || got.Tables[0].Name != "torrents" || got.Trackers[0].Tracker != "rutor" {
			t.Fatalf("tables/trackers missing: %+v", got)
		}
	}
	if n := store.calls.Load(); n != 1 {
		t.Fatalf("StorageStats was called %d times, want 1 (the answer must be cached)", n)
	}
}

// The refresh button on the page must be able to get fresh numbers without
// waiting out the minute.
func TestStatsDBRefreshBypassesCache(t *testing.T) {
	store := &countingStore{}
	s := dbStatsServer(store)

	s.handleStatsDB(httptest.NewRecorder(), httptest.NewRequest("GET", "/stats/db", nil))
	s.handleStatsDB(httptest.NewRecorder(), httptest.NewRequest("GET", "/stats/db?refresh=1", nil))
	if n := store.calls.Load(); n != 2 {
		t.Fatalf("StorageStats was called %d times, want 2", n)
	}
}

// A backend that cannot count itself (the file store of an older build, a fake
// in a test) still gets a card with the backend name instead of an error page.
func TestStatsDBWithoutStatsSource(t *testing.T) {
	s := &Server{
		Config: app.Config{},
		DB:     &countingStoreStorage{},
	}
	rec := httptest.NewRecorder()
	s.handleStatsDB(rec, httptest.NewRequest("GET", "/stats/db", nil))
	if rec.Code != 200 {
		t.Fatalf("status = %d", rec.Code)
	}
	var got storage.StorageStats
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.Backend != "files" {
		t.Fatalf("backend = %q, want files", got.Backend)
	}
}

// A database that cannot be counted must say so: a card full of zeros reads as
// an empty database, which is a different and much more alarming claim.
func TestStatsDBReportsBackendError(t *testing.T) {
	store := &countingStore{err: context.DeadlineExceeded}
	s := dbStatsServer(store)
	rec := httptest.NewRecorder()
	s.handleStatsDB(rec, httptest.NewRequest("GET", "/stats/db", nil))
	if rec.Code != 500 {
		t.Fatalf("status = %d, want 500 (body: %s)", rec.Code, rec.Body.String())
	}
}

// countingStoreStorage is a Storage without StorageStats.
type countingStoreStorage struct{ storage.Store }

// The cache is time-bounded, not forever: after the TTL the numbers are
// recomputed. The TTL is a package constant, so the test waits it out on a
// clock it can move — the cache timestamp is set in the past instead.
func TestStatsDBRecountsAfterTTL(t *testing.T) {
	store := &countingStore{}
	s := dbStatsServer(store)
	if _, err := s.dbStats(context.Background(), false); err != nil {
		t.Fatalf("first: %v", err)
	}
	s.dbStatsCache.mu.Lock()
	s.dbStatsCache.at = time.Now().Add(-dbStatsTTL - time.Second)
	s.dbStatsCache.mu.Unlock()
	if _, err := s.dbStats(context.Background(), false); err != nil {
		t.Fatalf("second: %v", err)
	}
	if n := store.calls.Load(); n != 2 {
		t.Fatalf("StorageStats was called %d times, want 2", n)
	}
}
