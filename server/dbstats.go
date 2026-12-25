package server

import (
	"context"
	"log"
	"net/http"
	"sync"
	"time"

	"jacorange/storage"
)

// /stats/db — how much is stored and how much room it takes.
//
// The numbers come from the backend itself: PostgreSQL answers from its own
// catalogues (pg_database_size, per-table heap and index sizes, exact count(*)
// per table, a GROUP BY tracker), the file store counts its index and walks
// Data/fdb. Both are real work — a couple of sequential scans or 131k stat
// calls — so the answer is cached for a minute: the stats page is polled and
// refreshed, and "how big is the database" is not a question whose answer
// changes between two clicks.
const dbStatsTTL = time.Minute

type dbStatsCache struct {
	mu  sync.Mutex
	at  time.Time
	row storage.StorageStats
	err error
}

func (s *Server) handleStatsDB(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "GET only"})
		return
	}
	refresh := firstQuery(r.URL.Query(), "refresh", "force") != ""
	stats, err := s.dbStats(r.Context(), refresh)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeCanonicalJSON(w, http.StatusOK, stats)
}

// dbStats returns the cached statistics, recomputing them when the cache is
// older than dbStatsTTL or when the caller asked for a refresh.
func (s *Server) dbStats(ctx context.Context, refresh bool) (storage.StorageStats, error) {
	src, ok := s.DB.(storage.StatsSource)
	if !ok {
		// A backend that cannot count itself still gets a card: the name alone
		// beats a 404 and a blank space on the page.
		return storage.StorageStats{
			Backend:     s.backendName(),
			CollectedAt: time.Now().UTC().Format(time.RFC3339),
		}, nil
	}

	c := &s.dbStatsCache
	c.mu.Lock()
	defer c.mu.Unlock()
	if !refresh && !c.at.IsZero() && time.Since(c.at) < dbStatsTTL {
		return c.row, c.err
	}
	stats, err := src.StorageStats(ctx)
	c.at = time.Now()
	c.row = stats
	c.err = err
	return stats, err
}

// backendName is what the store is, for the places that only need the label.
func (s *Server) backendName() string {
	if s.GetConfig().Postgres.Enable {
		return "postgresql"
	}
	return "files"
}

// WarmDBStats fills the cache in the background so the first visit to the
// stats page does not wait for a count(*): the numbers are ready before anyone
// asks, and a slow database cannot hold up a page load.
func (s *Server) WarmDBStats(ctx context.Context) {
	go func() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(30 * time.Second):
		}
		if _, err := s.dbStats(ctx, false); err != nil {
			log.Printf("dbstats: %v", err)
		}
	}()
}
