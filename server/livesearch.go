package server

import (
	"context"
	"errors"
	"log"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"jacorange/app"
	"jacorange/core"
	"jacorange/search"
	"jacorange/storage"
)

// On-demand search.
//
// The index only holds what a parse sweep has already walked past. A client
// asking for a title nobody parsed yet got an empty answer — the request never
// left the process. Lampa-facing endpoints therefore return the current index
// immediately and refresh it in the background: the next request gets fresh
// rows, including rows from configured trackers that had not been parsed yet.
// Torznab/Prowlarr retain the synchronous empty-result path for client
// compatibility.
//
// The shape matters in three places:
//
//   - The searches run on their own context, not the request's. A client that
//     hangs up or gets an immediate stale answer must not cancel a tracker
//     fetch that would have landed rows in the index: the next caller asks the
//     same question and the DB answers it in milliseconds.
//   - The synchronous path (Torznab/Prowlarr) waits at most the configured
//     budget for the first answers. Lampa endpoints answer instantly while
//     there are visible rows; when the local result is empty (including rows
//     hidden by the dead-torrent filter), the request waits up to the same
//     budget for a live lookup instead of answering with an empty list before
//     the trackers have been asked.
//   - One query is asked once per cache window, and never twice at the same
//     time. Lampa fans a single title out over /api/v1.0/torrents, qualitys
//     and the Jackett endpoint within milliseconds of each other; without the
//     single-flight each of them would walk into the trackers again. An empty
//     visible result deliberately bypasses the long query cache window: the
//     user pressed refresh on an empty list, not on an already-answered one.

// quickSearcher is a parser that can look a title up on its tracker right now.
// Implementations store what they find (they already own the merge/save path)
// and return how many rows were added or updated.
type quickSearcher interface {
	QuickSearch(ctx context.Context, query string) (int, error)
}

// hintedQuickSearcher is an optional extension of quickSearcher: it receives
// the client's card filters so a tracker search page ordered by date can pick
// the film/serial the card asked for instead of the newest same-named rows.
type hintedQuickSearcher interface {
	QuickSearchHinted(ctx context.Context, query string, hint search.LiveSearchHint) (int, error)
}

// liveSearchRun is one in-flight lookup for a query. The channel is closed when
// every tracker has answered (or timed out), so a second caller can wait for
// the first one's results instead of duplicating the work.
type liveSearchRun struct {
	done chan struct{}
	// wake gets a non-blocking ping when any tracker saved rows, so a waiting
	// Lampa request can re-read the index without waiting for the slowest
	// tracker to time out.
	wake chan struct{}
}

// liveSearchRecord is what a lookup left behind: when it started, and whether
// it added anything to the index.
type liveSearchRecord struct {
	when  time.Time
	empty bool
}

// liveSearchState is the per-server bookkeeping for on-demand lookups.
type liveSearchState struct {
	mu       sync.Mutex
	lastRun  map[string]liveSearchRecord
	inflight map[string]*liveSearchRun
}

// liveSearchEmptyCacheWindow is how long a run that added nothing suppresses
// the next lookup of the same title. A run that found rows keeps the configured
// window: the title is in the index now and the DB answers it in milliseconds.
// A run that found nothing is worth repeating after a minute — a tracker that
// was rate-limited, or had not walked that section yet, answers the second time.
// (A variable, not a constant, so a test can shorten it.)
var liveSearchEmptyCacheWindow = 60 * time.Second

// liveSearchTrackers lists every tracker that can answer a query on demand,
// in a stable order so the log lines and the config filter do not depend on
// map iteration.
func (s *Server) liveSearchTrackers() []string {
	return []string{"bitru", "kinozal", "nnmclub", "rutracker", "rutrackerru", "uztracker"}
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
	case "rutracker":
		if s.RutrackerParser != nil {
			return s.RutrackerParser
		}
	case "rutrackerru":
		if s.RuTrackerRUParser != nil {
			return s.RuTrackerRUParser
		}
	case "uztracker":
		if s.UzTrackerParser != nil {
			return s.UzTrackerParser
		}
	case "kinozal":
		if s.KinozalParser != nil {
			return s.KinozalParser
		}
	case "bitru":
		if s.BitruParser != nil {
			return s.BitruParser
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

type jackettSearchContextDB interface {
	JackettSearchContext(context.Context, storage.SearchParams) (storage.JackettResult, error)
}

func (s *Server) jackettSearch(ctx context.Context, p storage.SearchParams) (storage.JackettResult, error) {
	// A query carrying an info-hash or magnet is an indexed lookup, not a
	// fuzzy title search. Use the store's single FindByBTIH index path.
	if h, ok := parseBTIHQuery(p.Query); ok {
		items, err := s.DB.FindByBTIH(ctx, h)
		return storage.JackettResult{Results: items}, err
	}
	if db, ok := s.DB.(jackettSearchContextDB); ok {
		return db.JackettSearchContext(ctx, p)
	}
	return s.DB.JackettSearch(p)
}

type torrentsSearchContextDB interface {
	TorrentsSearchContext(context.Context, storage.TorrentsParams) ([]storage.TorrentDetails, error)
}

func (s *Server) torrentsSearch(ctx context.Context, p storage.TorrentsParams) ([]storage.TorrentDetails, error) {
	if h, ok := parseBTIHQuery(p.Search); ok {
		return s.DB.FindByBTIH(ctx, h)
	}
	if h, ok := parseBTIHQuery(p.AltName); ok {
		return s.DB.FindByBTIH(ctx, h)
	}
	if db, ok := s.DB.(torrentsSearchContextDB); ok {
		return db.TorrentsSearchContext(ctx, p)
	}
	return s.DB.TorrentsSearch(p)
}

type qualitysContextDB interface {
	QualitysContext(context.Context, string, string, string, int, int) (map[string]map[int]storage.QualityRowJSON, error)
}

type qualitysFilterDB interface {
	QualitysFiltered(ctx context.Context, name, originalname, typ string, page, take int, filter search.BucketFilter) (map[string]map[int]storage.QualityRowJSON, error)
}

func (s *Server) qualitysSearch(ctx context.Context, name, originalname, typ string, page, take int) (map[string]map[int]storage.QualityRowJSON, error) {
	if s.liveSearchEnabled() {
		if db, ok := s.DB.(qualitysFilterDB); ok {
			return db.QualitysFiltered(ctx, name, originalname, typ, page, take, s.filterDeadBuckets)
		}
	}
	if db, ok := s.DB.(qualitysContextDB); ok {
		return db.QualitysContext(ctx, name, originalname, typ, page, take)
	}
	return s.DB.Qualitys(name, originalname, typ, page, take)
}

func (s *Server) liveSearchEnabled() bool {
	return s.GetConfig().LiveSearch.Enable
}

// liveSearch asks the trackers for `query` and waits up to the configured
// budget for the first answers. It reports whether the caller should re-read
// the index: true when a lookup ran (or was already running) for this query.
func (s *Server) liveSearch(ctx context.Context, query string) bool {
	return s.liveSearchQueries(ctx, []string{query})
}

// liveSearchPlan is one prepared lookup. started is true when this caller
// created the run and must launch it; false means the same query is already in
// flight and the caller can wait for (or simply share) that run.
type liveSearchPlan struct {
	key     string
	queries []string
	hint    search.LiveSearchHint
	run     *liveSearchRun
	budget  time.Duration
	started bool
}

// planLiveSearch applies the enable gate, query normalisation, single-flight
// and cache window. It returns nil when there is nothing to do.
func (s *Server) planLiveSearch(queries ...string) *liveSearchPlan {
	return s.planLiveSearchWith(search.LiveSearchHint{}, false, queries)
}

// planLiveSearchForced prepares a lookup for an empty visible Lampa result.
// Such a request has nothing to show from the index, so the long query cache
// window must not turn it into an instant []: it still shares an in-flight run
// and still respects the enable gate.
func (s *Server) planLiveSearchForced(queries ...string) *liveSearchPlan {
	return s.planLiveSearchWith(search.LiveSearchHint{}, true, queries)
}

// planLiveSearchWith is the hint-aware form of planLiveSearch. The hint is
// part of the key: the same title as a 2019 film and as a 2026 series are two
// different searches. An empty hint keeps the previous key format.
func (s *Server) planLiveSearchWith(hint search.LiveSearchHint, ignoreCache bool, queries []string) *liveSearchPlan {
	queries = liveQueryList(queries...)
	if len(queries) == 0 || !s.liveSearchEnabled() {
		return nil
	}
	hint = hint.Normalized()
	cfg := s.GetConfig()
	budget := time.Duration(cfg.LiveSearch.TimeoutMs) * time.Millisecond
	if budget <= 0 {
		budget = time.Duration(app.DefaultLiveSearchTimeoutMs) * time.Millisecond
	}
	cacheWindow := time.Duration(cfg.LiveSearch.CacheSeconds) * time.Second
	key := liveSearchKey(queries)
	if hk := hint.Key(); hk != "" {
		key += "#" + hk
	}

	s.live.mu.Lock()
	if s.live.inflight == nil {
		s.live.inflight = make(map[string]*liveSearchRun)
	}
	if s.live.lastRun == nil {
		s.live.lastRun = make(map[string]liveSearchRecord)
	}
	if run, ok := s.live.inflight[key]; ok {
		s.live.mu.Unlock()
		return &liveSearchPlan{key: key, queries: queries, hint: hint, run: run, budget: budget}
	}
	if !ignoreCache && cacheWindow > 0 {
		if rec, ok := s.live.lastRun[key]; ok && time.Since(rec.when) < liveCacheWindow(rec, cacheWindow) {
			s.live.mu.Unlock()
			return nil
		}
	}
	run := &liveSearchRun{done: make(chan struct{}), wake: make(chan struct{}, 1)}
	s.live.inflight[key] = run
	s.live.lastRun[key] = liveSearchRecord{when: time.Now()}
	// One entry per distinct query, forever, would be a slow leak on a server
	// that answers clients all day. When the map has grown, drop what is past
	// any cache window — those entries can no longer suppress a lookup.
	if len(s.live.lastRun) > 512 {
		horizon := time.Now().Add(-time.Hour)
		for k, rec := range s.live.lastRun {
			if rec.when.Before(horizon) {
				delete(s.live.lastRun, k)
			}
		}
	}
	s.live.mu.Unlock()
	return &liveSearchPlan{key: key, queries: queries, hint: hint, run: run, budget: budget, started: true}
}

// liveSearchQueries is the synchronous form used by clients that expect an
// empty-result lookup to be filled before the response (Torznab/Prowlarr).
// Lampa sends Query=Josephine and title=Джозефина: the Russian trackers are
// asked for the Russian name first and the Latin one after it
// (orderLiveQueries), and both spellings write into the same index rows, so the
// caller re-reads once.
func (s *Server) liveSearchQueries(ctx context.Context, queries []string) bool {
	return s.liveSearchQueriesHinted(ctx, queries, search.LiveSearchHint{})
}

func (s *Server) liveSearchQueriesHinted(ctx context.Context, queries []string, hint search.LiveSearchHint) bool {
	plan := s.planLiveSearchWith(hint, false, queries)
	if plan == nil {
		return false
	}
	if plan.started {
		s.runLiveSearch(plan.key, plan.queries, plan.hint, plan.run)
	}
	return s.waitLiveSearch(ctx, plan.run, plan.budget)
}

// refreshLiveSearch schedules an on-demand lookup and returns without waiting
// for the trackers. Lampa handlers use it even when the index already returned
// rows, so the current response stays instant and the next one sees the fresh
// index. An already-running lookup is shared (single-flight), and the cache
// window still prevents a storm from repeated requests.
func (s *Server) refreshLiveSearch(queries ...string) bool {
	return s.refreshLiveSearchHinted(search.LiveSearchHint{}, queries...)
}

func (s *Server) refreshLiveSearchHinted(hint search.LiveSearchHint, queries ...string) bool {
	plan := s.planLiveSearchWith(hint, false, queries)
	if plan == nil {
		return false
	}
	if plan.started {
		s.runLiveSearch(plan.key, plan.queries, plan.hint, plan.run)
	}
	return true
}

// liveCacheWindow is how long a finished lookup suppresses the next one for the
// same title: the configured window when rows were added, and a much shorter
// one when the run found nothing (see liveSearchEmptyCacheWindow).
func liveCacheWindow(rec liveSearchRecord, configured time.Duration) time.Duration {
	if !rec.empty || configured < liveSearchEmptyCacheWindow {
		return configured
	}
	return liveSearchEmptyCacheWindow
}

// liveQueryList trims the spellings, drops the empty ones and the duplicates.
func liveQueryList(queries ...string) []string {
	out := make([]string, 0, len(queries))
	seen := make(map[string]struct{}, len(queries))
	for _, q := range queries {
		q = strings.TrimSpace(q)
		if q == "" {
			continue
		}
		k := core.SearchName(q)
		if k == "" {
			k = strings.ToLower(q)
		}
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, q)
	}
	return out
}

// liveSearchKey names a lookup: the spellings normalised the way the index
// stores names, sorted so that a title sent as "Джозефина, Josephine" and as
// "Josephine, Джозефина" is the same lookup.
func liveSearchKey(queries []string) string {
	keys := make([]string, 0, len(queries))
	for _, q := range queries {
		k := core.SearchName(q)
		if k == "" {
			k = strings.ToLower(strings.TrimSpace(q))
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return strings.Join(keys, "|")
}

// russianFirstTrackers are the trackers whose search box expects the Russian
// spelling of a title: asking them for "Josephine" while the client also said
// "Джозефина" only brings back Josephine Odhil and Tape Five.
var russianFirstTrackers = map[string]bool{
	"rutracker": true, "nnmclub": true, "uztracker": true, "rutrackerru": true,
}

// looksRussian reports whether the string carries Cyrillic letters.
func looksRussian(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Cyrillic, r) {
			return true
		}
	}
	return false
}

// orderLiveQueries returns the spellings to ask one tracker for, the one that
// tracker is most likely to understand first.
func orderLiveQueries(tracker string, queries []string) []string {
	var ru, latin []string
	for _, q := range queries {
		if looksRussian(q) {
			ru = append(ru, q)
			continue
		}
		latin = append(latin, q)
	}
	if russianFirstTrackers[strings.ToLower(strings.TrimSpace(tracker))] {
		return append(ru, latin...)
	}
	return append(latin, ru...)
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

// waitLiveSearchRows waits for all trackers of the run to answer, the budget
// to expire, or the client to disconnect. Every tracker wake refreshes the
// visible rows, but the response is not cut short by the first fast tracker:
// on a cold search "only nnmclub" was the common result a few seconds before
// rutracker and the others finished with their rows.
func (s *Server) waitLiveSearchRows(ctx context.Context, run *liveSearchRun, budget time.Duration, hasRows func() (bool, error)) error {
	if run == nil {
		return nil
	}
	if budget <= 0 {
		budget = time.Duration(app.DefaultLiveSearchTimeoutMs) * time.Millisecond
	}
	timer := time.NewTimer(budget)
	defer timer.Stop()
	for {
		if _, err := hasRows(); err != nil {
			return err
		}
		select {
		case <-run.wake:
		case <-run.done:
			_, err := hasRows()
			return err
		case <-timer.C:
			_, err := hasRows()
			return err
		case <-ctx.Done():
			return nil
		}
	}
}

// runLiveSearch fires every configured tracker at once and closes run.done
// when all of them have answered.
func (s *Server) runLiveSearch(key string, queries []string, hint search.LiveSearchHint, run *liveSearchRun) {
	cfg := s.GetConfig()
	trackers := s.configuredLiveTrackers(cfg.LiveSearch.Trackers)
	// Клиент ждёт только свой лимит. Фоновому поиску оставляем время на
	// решатель и получение magnet: иначе ответ Byparr за 90 с теряется
	// при клиентском лимите 30 с и каждом повторном запросе всё начинается заново.
	timeout := time.Duration(cfg.LiveSearch.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = time.Duration(app.DefaultLiveSearchTimeoutMs) * time.Millisecond
	}
	timeout *= 2
	if cfg.FlareSolverr.Enable {
		solveMs := cfg.FlareSolverr.MaxTimeout
		if solveMs <= 0 {
			solveMs = app.DefaultFlareSolverrMaxTimeout
		}
		// Два этапа: поисковая страница и загрузка карточек/торрентов.
		// Запас на HTTP соответствует таймауту решателя в core.
		solveTimeout := time.Duration(solveMs)*time.Millisecond + 20*time.Second
		timeout = max(timeout, 2*solveTimeout)
	}
	// Derive from the server lifecycle context, not the request: the run must
	// outlive the client that started it, but stop when the process shuts down.
	lctx, cancel := context.WithTimeout(s.baseContext(), timeout)

	var added atomic.Int32
	var wg sync.WaitGroup
	for _, name := range trackers {
		qs := s.liveSearcher(name)
		if qs == nil {
			continue
		}
		wg.Add(1)
		go func(name string, qs quickSearcher) {
			defer wg.Done()
			if n := s.searchOneTracker(lctx, name, qs, queries, hint); n > 0 {
				added.Add(n)
				select {
				case run.wake <- struct{}{}:
				default:
				}
			}
		}(name, qs)
	}

	s.Background(func() {
		wg.Wait()
		cancel()
		empty := added.Load() == 0
		s.live.mu.Lock()
		if empty {
			// Nothing landed. A tracker that was rate-limited, or had not
			// walked that section yet, answers the second time — so the
			// suppression window shrinks to a minute (liveCacheWindow).
			s.live.lastRun[key] = liveSearchRecord{when: time.Now(), empty: true}
		}
		delete(s.live.inflight, key)
		s.live.mu.Unlock()
		// Clear the bookkeeping before waking waiters so a request that
		// immediately retries an empty result does not share a finished run.
		close(run.done)
	})
}

// searchOneTracker asks one tracker for the spellings in the order that tracker
// prefers and reports how many rows were added. The first spelling that lands
// rows is the answer and the tracker is not asked again: the second spelling is
// for the case where the first one is simply not what that tracker names the
// title.
func (s *Server) searchOneTracker(ctx context.Context, name string, qs quickSearcher, queries []string, hint search.LiveSearchHint) int32 {
	var added int32
	for _, query := range orderLiveQueries(name, queries) {
		if ctx.Err() != nil {
			break
		}
		started := time.Now()
		var n int
		var err error
		if hq, ok := qs.(hintedQuickSearcher); ok {
			n, err = hq.QuickSearchHinted(ctx, query, hint)
		} else {
			n, err = qs.QuickSearch(ctx, query)
		}
		added += int32(n)
		switch {
		case errors.Is(err, core.ErrRateLimited):
			// Not a failure: the tracker asked for quiet and the parser is
			// waiting it out. Logged as a wait so a capped tracker does not
			// read as a broken one on /stats or in the log.
			log.Printf("livesearch: %s query=%q waits: %v", name, query, err)
		case err != nil:
			log.Printf("livesearch: %s query=%q failed in %s: %v", name, query, time.Since(started).Round(time.Millisecond), err)
		case n > 0:
			log.Printf("livesearch: %s query=%q added=%d in %s", name, query, n, time.Since(started).Round(time.Millisecond))
		}
		if n > 0 || errors.Is(err, core.ErrRateLimited) {
			break
		}
	}
	return added
}

// isSerialForLiveType maps the native /api/v1.0 type spelling onto the
// is_serial values shared with Jackett/Lampa (1 film, 2 serial, ...). Zero
// means the type is unknown and does not constrain the live lookup.
func isSerialForLiveType(typ string) int {
	switch strings.ToLower(strings.TrimSpace(typ)) {
	case "movie", "multfilm":
		return 1
	case "serial", "multserial":
		return 2
	case "tvshow":
		return 3
	case "docuserial", "documovie":
		return 4
	case "anime":
		return 5
	}
	return 0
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

// jackettLocalSearch reads the local index and applies the cheap query
// fallbacks when the direct result is missing or not relevant. answered is
// true when the local index has an answer worth returning unchanged.
func (s *Server) jackettLocalSearch(ctx context.Context, params storage.SearchParams) (res storage.JackettResult, answered bool, err error) {
	res, err = s.jackettSearch(ctx, params)
	if err != nil {
		return res, false, err
	}
	if len(res.Results) > 0 && search.RowsRelevant(res.Results, params.Year, params.Title, params.Query, params.TitleOriginal) {
		return res, true, nil
	}
	for _, fb := range searchFallbacks(params.Query) {
		retryParams := params
		retryParams.Query = fb.Query
		if retryParams.Year == 0 {
			retryParams.Year = fb.Year
		}
		if retry, retryErr := s.jackettSearch(ctx, retryParams); retryErr == nil && len(retry.Results) > 0 {
			return retry, true, nil
		}
	}
	return res, false, nil
}

// jackettSearchWithBackgroundRefresh is the Lampa path of the Jackett JSON
// endpoint: return visible local rows immediately and schedule the tracker
// refresh in the background; if filtering leaves nothing to show, wait for the
// live lookup and return its fresh rows in the same response.
func (s *Server) jackettSearchWithBackgroundRefresh(ctx context.Context, params storage.SearchParams, filter func([]storage.TorrentDetails) []storage.TorrentDetails) (storage.JackettResult, error) {
	local := func() (storage.JackettResult, error) {
		res, answered, err := s.jackettLocalSearch(ctx, params)
		if err != nil {
			return res, err
		}
		// Freshly saved tracker rows often have relased=0, so the strict year
		// query would hide them on the next request. Read once without the
		// year when the strict answer found nothing (the same fallback the
		// synchronous path uses after a live lookup).
		if !answered && params.Year > 0 {
			soft := params
			soft.Year = 0
			if live, liveErr := s.jackettSearch(ctx, soft); liveErr == nil && len(live.Results) > 0 {
				res = live
			}
		}
		if filter != nil {
			res.Results = filter(res.Results)
		}
		return res, nil
	}

	res, err := local()
	if err != nil {
		return res, err
	}
	queries := []string{params.Title, params.Query, params.TitleOriginal}
	hint := search.LiveSearchHint{Year: params.Year, IsSerial: params.IsSerial}
	if len(res.Results) > 0 {
		s.refreshLiveSearchHinted(hint, queries...)
		return res, nil
	}
	plan := s.planLiveSearchWith(hint, true, queries)
	if plan == nil {
		return res, nil
	}
	if plan.started {
		s.runLiveSearch(plan.key, plan.queries, plan.hint, plan.run)
	}
	err = s.waitLiveSearchRows(ctx, plan.run, plan.budget, func() (bool, error) {
		fresh, err := local()
		if err != nil {
			return false, err
		}
		res = fresh
		return len(fresh.Results) > 0, nil
	})
	return res, err
}

// jackettSearchWithLive is the synchronous path used by Torznab and Prowlarr:
// local index first, then the query fallbacks, and only when both come back
// empty an on-demand lookup whose rows are read straight after. It keeps their
// existing contract; Lampa's Jackett JSON endpoint uses
// jackettSearchWithBackgroundRefresh above.
//
// "The index can answer" means more than "the index returned rows": rows found
// by substring are not an answer to "180" (search.RowsRelevant), and a miss in
// the strict re-read is retried once without the year, because rows a tracker
// has just handed over often carry relased=0.
func (s *Server) jackettSearchWithLive(ctx context.Context, params storage.SearchParams) (storage.JackettResult, error) {
	res, answered, err := s.jackettLocalSearch(ctx, params)
	if err != nil || answered {
		return res, err
	}
	hint := search.LiveSearchHint{Year: params.Year, IsSerial: params.IsSerial}
	if !s.liveSearchQueriesHinted(ctx, []string{params.Title, params.Query, params.TitleOriginal}, hint) {
		return res, nil
	}
	if live, liveErr := s.jackettSearch(ctx, params); liveErr == nil && len(live.Results) > 0 {
		return live, nil
	}
	// The strict re-read drops the fresh rows (relased=0) the trackers just
	// handed us; one read without the year filter picks them up.
	if params.Year > 0 {
		soft := params
		soft.Year = 0
		if live, liveErr := s.jackettSearch(ctx, soft); liveErr == nil && len(live.Results) > 0 {
			return live, nil
		}
	}
	for _, fb := range searchFallbacks(params.Query) {
		retryParams := params
		retryParams.Query = fb.Query
		if retryParams.Year == 0 {
			retryParams.Year = fb.Year
		}
		if retry, retryErr := s.jackettSearch(ctx, retryParams); retryErr == nil && len(retry.Results) > 0 {
			return retry, nil
		}
	}
	return res, nil
}
