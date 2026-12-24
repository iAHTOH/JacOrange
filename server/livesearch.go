package server

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"jacred/app"
	"jacred/core"
	"jacred/filedb"
)

// On-demand search.
//
// The index only holds what a parse sweep has already walked past. A client
// asking for a title nobody parsed yet got an empty answer — the request never
// left the process. Jackett answered the same question by asking the trackers
// right then, holding the client's request open for a few seconds and keeping
// whatever came back; this file is that behaviour for jacred.
//
// The shape matters in three places:
//
//   - The searches run on their own context, not the request's. A client that
//     hangs up after its budget must not cancel a tracker fetch that would
//     have landed rows in the index: the next caller asks the same question
//     and the DB answers it in 2ms.
//   - The caller waits at most liveSearchTimeoutMs. Whatever arrived by then
//     is already saved (each tracker writes its own rows as it gets them), so
//     the handler's re-read of the index picks up a partial answer.
//   - One query is asked once per cache window, and never twice at the same
//     time. Lampa fans a single title out over /api/v1.0/torrents, qualitys
//     and the Jackett endpoint within milliseconds of each other; without the
//     single-flight each of them would walk into the trackers again.

// quickSearcher is a parser that can look a title up on its tracker right now.
// Implementations store what they find (they already own the merge/save path)
// and return how many rows were added or updated.
type quickSearcher interface {
	QuickSearch(ctx context.Context, query string) (int, error)
}

// liveSearchRun is one in-flight lookup for a query. The channel is closed when
// every tracker has answered (or timed out), so a second caller can wait for
// the first one's results instead of duplicating the work.
type liveSearchRun struct {
	done chan struct{}
}

// liveSearchState is the per-server bookkeeping for on-demand lookups.
type liveSearchState struct {
	mu       sync.Mutex
	lastRun  map[string]time.Time
	inflight map[string]*liveSearchRun
}

// liveSearchTrackers lists every tracker that can answer a query on demand,
// in a stable order so the log lines and the config filter do not depend on
// map iteration.
func (s *Server) liveSearchTrackers() []string {
	return []string{"kinozal", "nnmclub", "rutracker", "rutor"}
}

// liveSearcher returns the parser behind a tracker name, or nil when that
// tracker has no on-demand search.
func (s *Server) liveSearcher(name string) quickSearcher {
	name = strings.ToLower(strings.TrimSpace(name))
	// Test seam: a fake tracker replaces the real parser.
	if qs, ok := s.liveOverride[name]; ok {
		return qs
	}
	switch name {
	case "rutor":
		if s.RutorParser != nil {
			return s.RutorParser
		}
	case "rutracker":
		if s.RutrackerParser != nil {
			return s.RutrackerParser
		}
	case "kinozal":
		if s.KinozalParser != nil {
			return s.KinozalParser
		}
	case "nnmclub":
		if s.NNMClubParser != nil {
			return s.NNMClubParser
		}
	}
	return nil
}

// liveSearchEnabled reports whether a miss in the local index should be taken
// to the trackers. Nil-safe on the state so a hand-built Server in a test does
// not need it.
func (s *Server) liveSearchEnabled() bool {
	return s.GetConfig().LiveSearch.Enable
}

// liveSearch asks the trackers for `query` and waits up to the configured
// budget for the first answers. It reports whether the caller should re-read
// the index: true when a lookup ran (or was already running) for this query.
func (s *Server) liveSearch(ctx context.Context, query string) bool {
	query = strings.TrimSpace(query)
	if query == "" || !s.liveSearchEnabled() {
		return false
	}
	cfg := s.GetConfig()
	budget := time.Duration(cfg.LiveSearch.TimeoutMs) * time.Millisecond
	if budget <= 0 {
		budget = time.Duration(app.DefaultLiveSearchTimeoutMs) * time.Millisecond
	}
	cacheWindow := time.Duration(cfg.LiveSearch.CacheSeconds) * time.Second

	key := strings.ToLower(core.SearchName(query))
	if key == "" {
		key = strings.ToLower(query)
	}

	s.live.mu.Lock()
	if s.live.inflight == nil {
		s.live.inflight = make(map[string]*liveSearchRun)
	}
	if s.live.lastRun == nil {
		s.live.lastRun = make(map[string]time.Time)
	}
	if run, ok := s.live.inflight[key]; ok {
		s.live.mu.Unlock()
		return s.waitLiveSearch(ctx, run, budget)
	}
	if cacheWindow > 0 {
		if when, ok := s.live.lastRun[key]; ok && time.Since(when) < cacheWindow {
			s.live.mu.Unlock()
			return false
		}
	}
	run := &liveSearchRun{done: make(chan struct{})}
	s.live.inflight[key] = run
	s.live.lastRun[key] = time.Now()
	// One entry per distinct query, forever, would be a slow leak on a server
	// that answers clients all day. When the map has grown, drop what is past
	// any cache window — those entries can no longer suppress a lookup.
	if len(s.live.lastRun) > 512 {
		horizon := time.Now().Add(-time.Hour)
		for k, when := range s.live.lastRun {
			if when.Before(horizon) {
				delete(s.live.lastRun, k)
			}
		}
	}
	s.live.mu.Unlock()

	s.runLiveSearch(key, query, run)
	return s.waitLiveSearch(ctx, run, budget)
}

// waitLiveSearch blocks until the run finishes, the budget expires, or the
// caller gives up. It always reports true: rows may already be in the index
// from a partial run, and re-reading is cheap.
func (s *Server) waitLiveSearch(ctx context.Context, run *liveSearchRun, budget time.Duration) bool {
	timer := time.NewTimer(budget)
	defer timer.Stop()
	select {
	case <-run.done:
	case <-timer.C:
	case <-ctx.Done():
	}
	return true
}

// runLiveSearch fires every configured tracker at once and closes run.done
// when all of them have answered.
func (s *Server) runLiveSearch(key, query string, run *liveSearchRun) {
	cfg := s.GetConfig()
	trackers := s.configuredLiveTrackers(cfg.LiveSearch.Trackers)
	// The trackers get a budget of their own, double the caller's: the caller
	// stops waiting at its budget, but the fetches that are already in flight
	// finish and save, so the next request for the same title is a DB hit.
	timeout := time.Duration(cfg.LiveSearch.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = time.Duration(app.DefaultLiveSearchTimeoutMs) * time.Millisecond
	}
	//nolint:staticcheck // the run must outlive the request that started it
	lctx, cancel := context.WithTimeout(context.Background(), timeout*2)

	var wg sync.WaitGroup
	for _, name := range trackers {
		qs := s.liveSearcher(name)
		if qs == nil {
			continue
		}
		wg.Add(1)
		go func(name string, qs quickSearcher) {
			defer wg.Done()
			started := time.Now()
			added, err := qs.QuickSearch(lctx, query)
			switch {
			case errors.Is(err, core.ErrRateLimited):
				// Not a failure: the tracker asked for quiet and the parser is
				// waiting it out. Logged as a wait so a capped tracker does not
				// read as a broken one on /stats or in the log.
				log.Printf("livesearch: %s query=%q waits: %v", name, query, err)
			case err != nil:
				log.Printf("livesearch: %s query=%q failed in %s: %v", name, query, time.Since(started).Round(time.Millisecond), err)
			case added > 0:
				log.Printf("livesearch: %s query=%q added=%d in %s", name, query, added, time.Since(started).Round(time.Millisecond))
			}
		}(name, qs)
	}

	go func() {
		wg.Wait()
		cancel()
		close(run.done)
		s.live.mu.Lock()
		delete(s.live.inflight, key)
		s.live.mu.Unlock()
	}()
}

// configuredLiveTrackers applies the `livesearch.trackers` filter. An empty
// list means every tracker that can answer.
func (s *Server) configuredLiveTrackers(configured []string) []string {
	known := s.liveSearchTrackers()
	if len(configured) == 0 {
		return known
	}
	want := make(map[string]bool, len(configured))
	for _, t := range configured {
		want[strings.ToLower(strings.TrimSpace(t))] = true
	}
	out := make([]string, 0, len(known))
	for _, t := range known {
		if want[t] {
			out = append(out, t)
		}
	}
	return out
}

// handleCronQuickSearch exposes one tracker's on-demand search over HTTP, so
// the behaviour can be exercised without a client and a log line can be tied
// to a request.
func (s *Server) handleCronQuickSearch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	tracker := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("tracker")))
	query := strings.TrimSpace(r.URL.Query().Get("query"))
	if tracker == "" || query == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "tracker and query are required"})
		return
	}
	qs := s.liveSearcher(tracker)
	if qs == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "tracker has no on-demand search: " + tracker})
		return
	}
	started := time.Now()
	added, err := qs.QuickSearch(cronCtx(r), query)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "tracker": tracker, "query": query})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"tracker":   tracker,
		"query":     query,
		"added":     added,
		"elapsedMs": time.Since(started).Milliseconds(),
	})
}

// jackettSearchWithLive is the shared search path of the three Jackett-shaped
// endpoints: local index first, then the query fallbacks, and only when both
// come back empty an on-demand lookup whose rows are read straight after.
//
// The order is the point. A query the index can answer is never slowed down,
// and the trackers are only asked for a title the index genuinely does not
// hold — which is exactly the case a client sees as "the parser is not
// answering".
func (s *Server) jackettSearchWithLive(ctx context.Context, params filedb.SearchParams) (filedb.JackettResult, error) {
	res, err := s.DB.JackettSearch(params)
	if err != nil {
		return res, err
	}
	tryFallbacks := func() bool {
		for _, fb := range searchFallbacks(params.Query) {
			retryParams := params
			retryParams.Query = fb.Query
			if retryParams.Year == 0 {
				retryParams.Year = fb.Year
			}
			if retry, retryErr := s.DB.JackettSearch(retryParams); retryErr == nil && len(retry.Results) > 0 {
				res = retry
				return true
			}
		}
		return false
	}
	if len(res.Results) > 0 {
		return res, nil
	}
	if tryFallbacks() {
		return res, nil
	}
	query := params.Query
	if strings.TrimSpace(query) == "" {
		query = params.Title
	}
	if strings.TrimSpace(query) == "" {
		query = params.TitleOriginal
	}
	if !s.liveSearch(ctx, query) {
		return res, nil
	}
	if live, liveErr := s.DB.JackettSearch(params); liveErr == nil && len(live.Results) > 0 {
		return live, nil
	}
	tryFallbacks()
	return res, nil
}
