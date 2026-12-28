package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"jacorange/app"
	"jacorange/cron/bitru"
	"jacorange/search"
	"jacorange/storage"
)

// fakeQuick is a tracker that answers on demand, in a test.
type fakeQuick struct {
	calls atomic.Int32
	added int
	block chan struct{} // when non-nil, QuickSearch waits for it (or for ctx)
}

func (f *fakeQuick) QuickSearch(ctx context.Context, query string) (int, error) {
	f.calls.Add(1)
	if f.block != nil {
		select {
		case <-f.block:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	return f.added, nil
}

func liveServer(cfg app.LiveSearchSettings, trackers map[string]quickSearcher) *Server {
	return &Server{
		Config:       app.Config{LiveSearch: cfg},
		liveOverride: trackers,
	}
}

// A disabled feature must not touch the trackers at all — the index is the
// only answer, exactly as before this existed.
func TestLiveSearchOffByDefault(t *testing.T) {
	f := &fakeQuick{added: 3}
	s := liveServer(app.LiveSearchSettings{Enable: false, TimeoutMs: 50}, map[string]quickSearcher{"nnmclub": f})
	if s.liveSearch(context.Background(), "Дюна 3") {
		t.Error("liveSearch reported a lookup while disabled")
	}
	if n := f.calls.Load(); n != 0 {
		t.Errorf("a disabled live search queried the tracker %d times", n)
	}
}

func TestLiveSearchAsksTrackersAndWaits(t *testing.T) {
	f := &fakeQuick{added: 2}
	s := liveServer(app.LiveSearchSettings{Enable: true, TimeoutMs: 2000, CacheSeconds: 600},
		map[string]quickSearcher{"nnmclub": f})
	if !s.liveSearch(context.Background(), "Дюна 3") {
		t.Fatal("liveSearch did not report a lookup")
	}
	if n := f.calls.Load(); n != 1 {
		t.Errorf("tracker calls = %d, want 1", n)
	}
	// The run must be finished by the time liveSearch returns, or the caller
	// would re-read the index before the rows landed.
	deadline := time.Now().Add(time.Second)
	for {
		s.live.mu.Lock()
		_, inFlight := s.live.inflight["дюна3"]
		s.live.mu.Unlock()
		if !inFlight {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the lookup never finished")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// Lampa sends one title to several endpoints within milliseconds. Without the
// single-flight and the cache window each of those would walk into the
// trackers again.
func TestLiveSearchSameQueryIsAskedOnce(t *testing.T) {
	f := &fakeQuick{added: 1}
	s := liveServer(app.LiveSearchSettings{Enable: true, TimeoutMs: 2000, CacheSeconds: 600},
		map[string]quickSearcher{"nnmclub": f})
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.liveSearch(context.Background(), "Дюна 3")
		}()
	}
	wg.Wait()
	// And once more after everything settled, inside the cache window.
	if s.liveSearch(context.Background(), "Дюна 3") {
		t.Error("a query inside the cache window started another lookup")
	}
	if n := f.calls.Load(); n > 1 {
		t.Errorf("tracker calls = %d, want at most 1", n)
	}
}

// A different query is a different lookup.
func TestLiveSearchDifferentQueriesAreSeparate(t *testing.T) {
	f := &fakeQuick{}
	s := liveServer(app.LiveSearchSettings{Enable: true, TimeoutMs: 2000, CacheSeconds: 600},
		map[string]quickSearcher{"nnmclub": f})
	s.liveSearch(context.Background(), "Дюна")
	s.liveSearch(context.Background(), "Пацаны")
	if n := f.calls.Load(); n != 2 {
		t.Errorf("tracker calls = %d, want 2", n)
	}
}

// A tracker that hangs must not hold the client longer than the budget.
func TestLiveSearchRespectsBudget(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	f := &fakeQuick{block: block}
	s := liveServer(app.LiveSearchSettings{Enable: true, TimeoutMs: 60, CacheSeconds: 600},
		map[string]quickSearcher{"nnmclub": f})
	started := time.Now()
	if !s.liveSearch(context.Background(), "Дюна 3") {
		t.Fatal("liveSearch did not report a lookup")
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Errorf("liveSearch blocked for %s on a 60ms budget", elapsed)
	}
}

// The lookup runs on its own context: a client that hangs up must not cancel
// a fetch whose rows would have answered the next caller.
func TestLiveSearchSurvivesCallerGivingUp(t *testing.T) {
	block := make(chan struct{})
	f := &fakeQuick{block: block}
	s := liveServer(app.LiveSearchSettings{Enable: true, TimeoutMs: 5000, CacheSeconds: 600},
		map[string]quickSearcher{"nnmclub": f})
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(10 * time.Millisecond)
		cancel()
	}()
	s.liveSearch(ctx, "Дюна 3")
	close(block)
	// The run must still complete (and the tracker not be cancelled).
	deadline := time.Now().Add(time.Second)
	for {
		s.live.mu.Lock()
		_, inFlight := s.live.inflight["дюна3"]
		s.live.mu.Unlock()
		if !inFlight {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the lookup was cancelled with the caller")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// `livesearch.trackers` narrows the lookup to the named trackers only.
func TestLiveSearchTrackerFilter(t *testing.T) {
	nnmclubFake := &fakeQuick{}
	kinoFake := &fakeQuick{}
	s := liveServer(app.LiveSearchSettings{Enable: true, TimeoutMs: 2000, CacheSeconds: 600, Trackers: []string{"kinozal"}},
		map[string]quickSearcher{"nnmclub": nnmclubFake, "kinozal": kinoFake})
	s.liveSearch(context.Background(), "Дюна 3")
	if n := kinoFake.calls.Load(); n != 1 {
		t.Errorf("kinozal calls = %d, want 1", n)
	}
	if n := nnmclubFake.calls.Load(); n != 0 {
		t.Errorf("nnmclub was asked although livesearch.trackers excludes it (%d calls)", n)
	}
}

func TestLiveSearchRegistersBitru(t *testing.T) {
	s := &Server{BitruParser: &bitru.Parser{}}
	if got := s.liveSearcher("bitru"); got == nil {
		t.Fatal("bitru parser is not exposed as a live searcher")
	}
	found := false
	for _, name := range s.liveSearchTrackers() {
		if name == "bitru" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("bitru is missing from liveSearchTrackers")
	}
}

func TestLiveSearchEmptyTrackersMeansAllSupported(t *testing.T) {
	s := &Server{}
	got := s.configuredLiveTrackers(nil)
	want := s.liveSearchTrackers()
	if len(got) != len(want) {
		t.Fatalf("configuredLiveTrackers(nil) = %v, want all supported %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("configuredLiveTrackers(nil) = %v, want %v", got, want)
		}
	}
}

func TestLiveSearchIgnoresEmptyQuery(t *testing.T) {
	f := &fakeQuick{}
	s := liveServer(app.LiveSearchSettings{Enable: true, TimeoutMs: 100, CacheSeconds: 600},
		map[string]quickSearcher{"nnmclub": f})
	if s.liveSearch(context.Background(), "   ") {
		t.Error("an empty query started a lookup")
	}
	if n := f.calls.Load(); n != 0 {
		t.Errorf("tracker calls = %d, want 0", n)
	}
}

// waitLiveIdle blocks until no lookup is in flight, so a test can ask again
// without racing the run's own bookkeeping.
func waitLiveIdle(t *testing.T, s *Server) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		s.live.mu.Lock()
		n := len(s.live.inflight)
		s.live.mu.Unlock()
		if n == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the lookup never finished")
		}
		time.Sleep(time.Millisecond)
	}
}

// A run that added nothing must not silence the title for the whole configured
// window: "180" was asked once, found nothing, and the repeat ten minutes later
// was answered from the suppression map in 1ms.
func TestLiveCacheWindowShortensEmptyRuns(t *testing.T) {
	configured := 600 * time.Second
	if got := liveCacheWindow(liveSearchRecord{}, configured); got != configured {
		t.Errorf("window after a successful run = %s, want %s", got, configured)
	}
	if got := liveCacheWindow(liveSearchRecord{empty: true}, configured); got != liveSearchEmptyCacheWindow {
		t.Errorf("window after an empty run = %s, want %s", got, liveSearchEmptyCacheWindow)
	}
	// A configured window shorter than the empty one is left alone.
	if got := liveCacheWindow(liveSearchRecord{empty: true}, 10*time.Second); got != 10*time.Second {
		t.Errorf("window = %s, want the configured 10s", got)
	}
}

func TestLiveSearchEmptyRunIsAskedAgain(t *testing.T) {
	old := liveSearchEmptyCacheWindow
	liveSearchEmptyCacheWindow = 20 * time.Millisecond
	defer func() { liveSearchEmptyCacheWindow = old }()

	empty := &fakeQuick{added: 0}
	s := liveServer(app.LiveSearchSettings{Enable: true, TimeoutMs: 2000, CacheSeconds: 600},
		map[string]quickSearcher{"nnmclub": empty})
	s.liveSearch(context.Background(), "Дюна 3")
	waitLiveIdle(t, s)
	time.Sleep(3 * liveSearchEmptyCacheWindow)
	if !s.liveSearch(context.Background(), "Дюна 3") {
		t.Error("a run that added nothing suppressed the next lookup for the full window")
	}
	waitLiveIdle(t, s)
	if n := empty.calls.Load(); n != 2 {
		t.Errorf("tracker calls = %d, want 2", n)
	}

	// The same query after a run that *did* add rows stays suppressed: the rows
	// are in the index and the DB answers them in milliseconds.
	hit := &fakeQuick{added: 2}
	s2 := liveServer(app.LiveSearchSettings{Enable: true, TimeoutMs: 2000, CacheSeconds: 600},
		map[string]quickSearcher{"nnmclub": hit})
	s2.liveSearch(context.Background(), "Дюна 3")
	waitLiveIdle(t, s2)
	time.Sleep(3 * liveSearchEmptyCacheWindow)
	if s2.liveSearch(context.Background(), "Дюна 3") {
		t.Error("a run that added rows did not suppress the next lookup")
	}
	if n := hit.calls.Load(); n != 1 {
		t.Errorf("tracker calls = %d, want 1", n)
	}
}

// Lampa sends Query=Josephine&title=Джозефина. The Russian trackers are asked
// for the Russian name first; the Latin one is only for the case where the
// Russian name is not what that tracker calls the title.
func TestOrderLiveQueriesRussianFirst(t *testing.T) {
	queries := []string{"Josephine", "Джозефина"}
	for _, tracker := range []string{"nnmclub", "rutracker", "nnmclub"} {
		got := orderLiveQueries(tracker, queries)
		if len(got) != 2 || got[0] != "Джозефина" || got[1] != "Josephine" {
			t.Errorf("%s order = %v, want [Джозефина Josephine]", tracker, got)
		}
	}
	if got := orderLiveQueries("kinozal", queries); len(got) != 2 || got[0] != "Josephine" {
		t.Errorf("kinozal order = %v, want [Josephine Джозефина]", got)
	}
}

// queryRecorder remembers what a tracker was asked, in order.
type queryRecorder struct {
	mu      sync.Mutex
	queries []string
	added   map[string]int
}

func (q *queryRecorder) QuickSearch(_ context.Context, query string) (int, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.queries = append(q.queries, query)
	return q.added[query], nil
}

func (q *queryRecorder) asked() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return append([]string(nil), q.queries...)
}

func TestLiveSearchAsksBothSpellings(t *testing.T) {
	// The Russian name is what nnmclub knows the serial by, so the Latin one is
	// never asked — one lookup, not two.
	ru := &queryRecorder{added: map[string]int{"Джозефина": 3}}
	s := liveServer(app.LiveSearchSettings{Enable: true, TimeoutMs: 2000, CacheSeconds: 600},
		map[string]quickSearcher{"nnmclub": ru})
	if !s.liveSearchQueries(context.Background(), []string{"Josephine", "Джозефина"}) {
		t.Fatal("liveSearchQueries did not report a lookup")
	}
	waitLiveIdle(t, s)
	if got := ru.asked(); len(got) != 1 || got[0] != "Джозефина" {
		t.Errorf("nnmclub was asked %v, want [Джозефина]", got)
	}

	// Nothing found under the Russian name: the Latin spelling is tried too,
	// and the tracker is asked for both, Russian first.
	none := &queryRecorder{added: map[string]int{}}
	s2 := liveServer(app.LiveSearchSettings{Enable: true, TimeoutMs: 2000, CacheSeconds: 600},
		map[string]quickSearcher{"nnmclub": none})
	s2.liveSearchQueries(context.Background(), []string{"Josephine", "Джозефина"})
	waitLiveIdle(t, s2)
	if got := none.asked(); len(got) != 2 || got[0] != "Джозефина" || got[1] != "Josephine" {
		t.Errorf("nnmclub was asked %v, want [Джозефина Josephine]", got)
	}
}

// The same title sent in a different order, or twice, is the same lookup.
func TestLiveSearchKeyIsStable(t *testing.T) {
	if a, b := liveSearchKey(liveQueryList("Josephine", "Джозефина")), liveSearchKey(liveQueryList("Джозефина", "Josephine")); a != b {
		t.Errorf("keys differ: %q vs %q", a, b)
	}
	if got := liveSearchKey(liveQueryList("Джозефина", " джозефина ")); got != "джозефина" {
		t.Errorf("key = %q, want джозефина", got)
	}
	if got := liveQueryList("", "  ", "Джозефина", "Джозефина"); len(got) != 1 || got[0] != "Джозефина" {
		t.Errorf("liveQueryList = %v, want [Джозефина]", got)
	}
}

// fakeJackettDB answers JackettSearch from a function; the rest of the Storage
// contract is left to the embedded nil interface — the search path under test
// touches nothing else.
type fakeJackettDB struct {
	storage.Store
	mu     sync.Mutex
	params []storage.SearchParams
	rows   func(p storage.SearchParams) []storage.TorrentDetails
}

func (f *fakeJackettDB) JackettSearch(p storage.SearchParams) (storage.JackettResult, error) {
	f.mu.Lock()
	f.params = append(f.params, p)
	f.mu.Unlock()
	return storage.JackettResult{Results: f.rows(p)}, nil
}

// A substring hit is not an index answer: "180" answered by Veeam 13.0.1.180
// (relased=2011, so the year filter lets it through) has to send the search to
// the trackers instead of ending it.
func TestJackettGarbageAnswerStillAsksTrackers(t *testing.T) {
	garbage := []storage.TorrentDetails{{"title": "Veeam Backup 13.0.1.180", "name": "Veeam Backup 13.0.1.180", "originalname": "Veeam Backup", "relased": 2011, "url": "u1"}}
	db := &fakeJackettDB{rows: func(p storage.SearchParams) []storage.TorrentDetails {
		if p.Query == "180" {
			return garbage
		}
		return nil
	}}
	tracker := &fakeQuick{added: 1}
	s := &Server{
		Config:       app.Config{LiveSearch: app.LiveSearchSettings{Enable: true, TimeoutMs: 300, CacheSeconds: 600}},
		DB:           db,
		liveOverride: map[string]quickSearcher{"nnmclub": tracker},
	}
	if _, err := s.jackettSearchWithLive(context.Background(), storage.SearchParams{Query: "180", Year: 2011, IsSerial: 1}); err != nil {
		t.Fatal(err)
	}
	if n := tracker.calls.Load(); n == 0 {
		t.Error("a version number answered the search and the trackers were never asked")
	}
}

// The opposite: when the row really is the title, the trackers stay quiet.
func TestJackettRelevantAnswerSkipsTrackers(t *testing.T) {
	good := []storage.TorrentDetails{{"title": "180 (2011) BDRip 1080p", "name": "180", "originalname": "180", "relased": 2011, "url": "u1"}}
	db := &fakeJackettDB{rows: func(p storage.SearchParams) []storage.TorrentDetails { return good }}
	tracker := &fakeQuick{added: 1}
	s := &Server{
		Config:       app.Config{LiveSearch: app.LiveSearchSettings{Enable: true, TimeoutMs: 300, CacheSeconds: 600}},
		DB:           db,
		liveOverride: map[string]quickSearcher{"nnmclub": tracker},
	}
	res, err := s.jackettSearchWithLive(context.Background(), storage.SearchParams{Query: "180", Year: 2011, IsSerial: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Results) != 1 {
		t.Errorf("results = %d, want 1", len(res.Results))
	}
	if n := tracker.calls.Load(); n != 0 {
		t.Errorf("the trackers were asked %d times for a title the index knew", n)
	}
}

// After the live search the strict re-read comes back empty, because the row
// the tracker just saved has relased=0 while the caller asked for 2026. One
// read without the year picks it up.
func TestJackettSoftRereadWithoutYear(t *testing.T) {
	fresh := storage.TorrentDetails{"title": "Джозефина (2026) WEB-DL", "name": "Джозефина", "originalname": "Josephine", "relased": 0, "url": "u1"}
	var done atomic.Bool
	db := &fakeJackettDB{rows: func(p storage.SearchParams) []storage.TorrentDetails {
		if !done.Load() {
			return nil
		}
		if p.Year > 0 {
			// the strict read keeps the year filter
			return nil
		}
		if p.Query == "Джозефина" || p.Title == "Джозефина" {
			return []storage.TorrentDetails{fresh}
		}
		return nil
	}}
	tracker := &hookQuick{onCall: func() { done.Store(true) }}
	s := &Server{
		Config:       app.Config{LiveSearch: app.LiveSearchSettings{Enable: true, TimeoutMs: 300, CacheSeconds: 600}},
		DB:           db,
		liveOverride: map[string]quickSearcher{"nnmclub": tracker},
	}
	res, err := s.jackettSearchWithLive(context.Background(), storage.SearchParams{
		Query: "Josephine", Title: "Джозефина", TitleOriginal: "Josephine", Year: 2026, IsSerial: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Results) != 1 {
		t.Fatalf("results = %d, want the fresh row found without the year filter", len(res.Results))
	}
	if got := res.Results[0]["title"]; got != fresh["title"] {
		t.Errorf("title = %v, want %v", got, fresh["title"])
	}
	if tracker.calls.Load() == 0 {
		t.Error("the trackers were not asked at all")
	}
}

// funcQuick lets a test block a tracker call and update a fake index when the
// background lookup finishes.
type funcQuick func(context.Context, string) (int, error)

func (f funcQuick) QuickSearch(ctx context.Context, query string) (int, error) {
	return f(ctx, query)
}

// hookQuick is a tracker that adds a row on demand and tells the test that it
// did, so a fake index can start answering as the real one would.
type hookQuick struct {
	calls  atomic.Int32
	onCall func()
}

func (h *hookQuick) QuickSearch(_ context.Context, _ string) (int, error) {
	h.calls.Add(1)
	if h.onCall != nil {
		h.onCall()
	}
	return 1, nil
}

// fakeTorrentsDB answers TorrentsSearch from a function.
type fakeTorrentsDB struct {
	storage.Store
	rows func(p storage.TorrentsParams) []storage.TorrentDetails
}

func (f *fakeTorrentsDB) TorrentsSearch(p storage.TorrentsParams) ([]storage.TorrentDetails, error) {
	return f.rows(p), nil
}

// The v1.0 endpoint returns the current snapshot immediately even when the
// index only has a substring hit, and asks the trackers in the background. The
// next request sees the fresh row saved by the lookup.
func TestHandleTorrentsGarbageReturnsImmediateAndRefreshesInBackground(t *testing.T) {
	garbage := storage.TorrentDetails{"title": "Veeam Backup 13.0.1.180", "name": "Veeam Backup 13.0.1.180", "originalname": "Veeam Backup", "relased": 2011, "url": "u1", "trackerName": "nnmclub"}
	fresh := storage.TorrentDetails{"title": "180 (2011) HDRip", "name": "180", "originalname": "180", "relased": 0, "url": "u2", "trackerName": "nnmclub"}
	var done atomic.Bool
	db := &fakeTorrentsDB{rows: func(p storage.TorrentsParams) []storage.TorrentDetails {
		if !done.Load() {
			return []storage.TorrentDetails{garbage}
		}
		if p.Relased > 0 {
			// The newly saved row has relased=0; the strict year query keeps
			// only the old garbage until the soft read is used below.
			return []storage.TorrentDetails{garbage}
		}
		return []storage.TorrentDetails{fresh}
	}}
	tracker := &hookQuick{onCall: func() { done.Store(true) }}
	s := &Server{
		Config:       app.Config{LiveSearch: app.LiveSearchSettings{Enable: true, TimeoutMs: 300, CacheSeconds: 600}},
		DB:           db,
		cache:        newSearchCache(time.Minute, 100),
		liveOverride: map[string]quickSearcher{"nnmclub": tracker},
	}
	rec := httptest.NewRecorder()
	s.handleTorrents(rec, httptest.NewRequest("GET", "/api/v1.0/torrents?search=180&relased=2011", nil))
	if rec.Code != 200 {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	var out []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("response is not a JSON array: %v", err)
	}
	if len(out) != 1 || out[0]["title"] != garbage["title"] {
		t.Errorf("first response = %v, want the current index snapshot", out)
	}
	waitLiveIdle(t, s)
	if tracker.calls.Load() == 0 {
		t.Error("the trackers were never asked in the background")
	}
	// The same URL on the second request sees the fresh row saved with
	// relased=0: the soft read without the strict year filter surfaces it.
	second := httptest.NewRecorder()
	s.handleTorrents(second, httptest.NewRequest("GET", "/api/v1.0/torrents?search=180&relased=2011", nil))
	var secondOut []map[string]any
	if err := json.Unmarshal(second.Body.Bytes(), &secondOut); err != nil {
		t.Fatal(err)
	}
	if len(secondOut) != 1 || secondOut[0]["title"] != fresh["title"] {
		t.Errorf("second response = %v, want the fresh background row", secondOut)
	}
}

// Lampa's first request must not wait for trackers when the index already has
// rows. It gets the current rows immediately, the lookup runs in the
// background, and the next request sees what the lookup saved.
func TestHandleTorrentsReturnsExistingRowsAndRefreshesInBackground(t *testing.T) {
	old := storage.TorrentDetails{"title": "Дюна (2021) BDRip", "name": "Дюна", "originalname": "Dune", "relased": 2021, "url": "u1", "trackerName": "nnmclub"}
	fresh := storage.TorrentDetails{"title": "Дюна (2021) WEB-DL", "name": "Дюна", "originalname": "Dune", "relased": 2021, "url": "u2", "trackerName": "rutracker"}
	var refreshed atomic.Bool
	db := &fakeTorrentsDB{rows: func(p storage.TorrentsParams) []storage.TorrentDetails {
		if refreshed.Load() {
			return []storage.TorrentDetails{old, fresh}
		}
		return []storage.TorrentDetails{old}
	}}
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseNow := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseNow()
	started := make(chan struct{})
	var startedOnce sync.Once
	tracker := funcQuick(func(ctx context.Context, _ string) (int, error) {
		startedOnce.Do(func() { close(started) })
		select {
		case <-release:
			refreshed.Store(true)
			return 1, nil
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	})
	s := &Server{
		Config: app.Config{LiveSearch: app.LiveSearchSettings{
			Enable: true, TimeoutMs: 2000, CacheSeconds: 600,
		}},
		DB:           db,
		cache:        newSearchCache(time.Minute, 100),
		liveOverride: map[string]quickSearcher{"nnmclub": tracker},
	}
	first := httptest.NewRecorder()
	requestStarted := time.Now()
	s.handleTorrents(first, httptest.NewRequest("GET", "/api/v1.0/torrents?search=Дюна&relased=2021", nil))
	if elapsed := time.Since(requestStarted); elapsed > 500*time.Millisecond {
		t.Fatalf("первый запрос Lampa ждал трекеры %s вместо немедленного ответа", elapsed)
	}
	if first.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", first.Code, first.Body.String())
	}
	var firstOut []map[string]any
	if err := json.Unmarshal(first.Body.Bytes(), &firstOut); err != nil {
		t.Fatal(err)
	}
	if len(firstOut) != 1 || firstOut[0]["title"] != old["title"] {
		t.Fatalf("первый ответ = %v, ждали текущую строку из индекса", firstOut)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("фоновый поиск не запущен, хотя в базе уже были фильмы")
	}
	releaseNow()
	waitLiveIdle(t, s)

	second := httptest.NewRecorder()
	s.handleTorrents(second, httptest.NewRequest("GET", "/api/v1.0/torrents?search=Дюна&relased=2021", nil))
	var secondOut []map[string]any
	if err := json.Unmarshal(second.Body.Bytes(), &secondOut); err != nil {
		t.Fatal(err)
	}
	if len(secondOut) != 2 {
		t.Fatalf("второй ответ = %v, ждали сохранённые фоновым поиском строки", secondOut)
	}
}

// An empty visible result must not turn into an instant []: Lampa pressed
// refresh on a title it has nothing to show for, so the request waits for the
// live lookup and returns the rows it found in the same response.
func TestHandleTorrentsEmptyWaitsForLiveSearch(t *testing.T) {
	fresh := storage.TorrentDetails{"title": "Микки 17 (2025) BDRip", "name": "Микки 17", "originalname": "Mickey 17", "relased": 2025, "url": "u2", "trackerName": "rutracker"}
	var refreshed atomic.Bool
	db := &fakeTorrentsDB{rows: func(p storage.TorrentsParams) []storage.TorrentDetails {
		if refreshed.Load() {
			return []storage.TorrentDetails{fresh}
		}
		return nil
	}}
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseNow := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseNow()
	started := make(chan struct{})
	var startedOnce sync.Once
	tracker := funcQuick(func(ctx context.Context, _ string) (int, error) {
		startedOnce.Do(func() { close(started) })
		select {
		case <-release:
			refreshed.Store(true)
			return 1, nil
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	})
	s := &Server{
		Config: app.Config{LiveSearch: app.LiveSearchSettings{
			Enable: true, TimeoutMs: 2000, CacheSeconds: 600,
		}},
		DB:           db,
		cache:        newSearchCache(time.Minute, 100),
		liveOverride: map[string]quickSearcher{"nnmclub": tracker},
	}
	path := "/api/v1.0/torrents?search=" + url.QueryEscape("Микки 17") + "&relased=2025"
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		s.handleTorrents(rec, httptest.NewRequest("GET", path, nil))
		done <- rec
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("поиск по трекерам не запущен для пустого результата")
	}
	select {
	case rec := <-done:
		t.Fatalf("пустой запрос Lampa вернулся до ответа трекеров: %s", rec.Body.String())
	case <-time.After(50 * time.Millisecond):
	}
	releaseNow()
	var first *httptest.ResponseRecorder
	select {
	case first = <-done:
	case <-time.After(time.Second):
		t.Fatal("пустой запрос Lampa так и не дождался трекеров")
	}
	if first.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", first.Code, first.Body.String())
	}
	var out []map[string]any
	if err := json.Unmarshal(first.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 || out[0]["title"] != fresh["title"] {
		t.Fatalf("ответ = %v, ждали строку живого поиска в этом же запросе", out)
	}
	waitLiveIdle(t, s)
}

// A cold Lampa query must wait for the other trackers up to the configured
// budget instead of returning as soon as the first fast tracker has rows:
// otherwise the user sees "only nnmclub" for a title every tracker carries.
func TestHandleTorrentsWaitsForAllTrackersWithinBudget(t *testing.T) {
	fastRow := storage.TorrentDetails{"title": "Медленный дуэт (2026) WEB-DL", "name": "Медленный дуэт", "originalname": "Slow Duet", "relased": 2026, "url": "u1", "trackerName": "nnmclub"}
	slowRow := storage.TorrentDetails{"title": "Медленный дуэт (2026) BDRip 1080p", "name": "Медленный дуэт", "originalname": "Slow Duet", "relased": 2026, "url": "u2", "trackerName": "rutracker"}
	var mu sync.Mutex
	var rows []storage.TorrentDetails
	add := func(row storage.TorrentDetails) {
		mu.Lock()
		rows = append(rows, row)
		mu.Unlock()
	}
	db := &fakeTorrentsDB{rows: func(storage.TorrentsParams) []storage.TorrentDetails {
		mu.Lock()
		defer mu.Unlock()
		return append([]storage.TorrentDetails(nil), rows...)
	}}
	fast := funcQuick(func(ctx context.Context, _ string) (int, error) {
		time.Sleep(20 * time.Millisecond)
		add(fastRow)
		return 1, nil
	})
	slow := funcQuick(func(ctx context.Context, _ string) (int, error) {
		time.Sleep(120 * time.Millisecond)
		add(slowRow)
		return 1, nil
	})
	s := &Server{
		Config: app.Config{LiveSearch: app.LiveSearchSettings{
			Enable: true, TimeoutMs: 1000, CacheSeconds: 600,
		}},
		DB:           db,
		cache:        newSearchCache(time.Minute, 100),
		liveOverride: map[string]quickSearcher{"nnmclub": fast, "rutracker": slow},
	}
	started := time.Now()
	rec := httptest.NewRecorder()
	path := "/api/v1.0/torrents?search=" + url.QueryEscape("Медленный дуэт")
	s.handleTorrents(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if elapsed := time.Since(started); elapsed < 100*time.Millisecond {
		t.Fatalf("ответ вернулся через %s, не дождавшись остальных трекеров", elapsed)
	}
	var out []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out) != 2 {
		t.Fatalf("rows = %d, want both trackers: %s", len(out), rec.Body.String())
	}
	s.Wait()
}

func TestLiveSearchKeepsSlowSolverResultsAfterClientBudget(t *testing.T) {
	fresh := storage.TorrentDetails{
		"title": "Ход королевы (2020) WEB-DL", "name": "Ход королевы",
		"url": "u1", "trackerName": "rutracker",
	}
	var refreshed atomic.Bool
	tracker := funcQuick(func(ctx context.Context, _ string) (int, error) {
		select {
		case <-time.After(150 * time.Millisecond):
			refreshed.Store(true)
			return 1, nil
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	})
	s := &Server{
		Config: app.Config{
			LiveSearch:   app.LiveSearchSettings{Enable: true, TimeoutMs: 20, CacheSeconds: 600},
			FlareSolverr: app.FlareSolverrSettings{Enable: true, MaxTimeout: 1000},
		},
		DB: &fakeTorrentsDB{rows: func(storage.TorrentsParams) []storage.TorrentDetails {
			if refreshed.Load() {
				return []storage.TorrentDetails{fresh}
			}
			return nil
		}},
		liveOverride: map[string]quickSearcher{"rutracker": tracker},
	}
	path := "/api/v1.0/torrents?search=" + url.QueryEscape("Ход королевы")
	first := httptest.NewRecorder()
	started := time.Now()
	s.handleTorrents(first, httptest.NewRequest(http.MethodGet, path, nil))
	if elapsed := time.Since(started); elapsed > 500*time.Millisecond {
		t.Fatalf("клиент ждал медленный обход вместо своего лимита: %s", elapsed)
	}
	if first.Body.String() != "[]" {
		t.Fatalf("первый ответ до окончания обхода: %s", first.Body.String())
	}
	waitLiveIdle(t, s)
	if !refreshed.Load() {
		t.Fatal("фоновый поиск отменён раньше установленного таймаута решателя")
	}
	second := httptest.NewRecorder()
	s.handleTorrents(second, httptest.NewRequest(http.MethodGet, path, nil))
	var rows []map[string]any
	if err := json.Unmarshal(second.Body.Bytes(), &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0]["title"] != fresh["title"] {
		t.Fatalf("повторный запрос не увидел результат фонового поиска: %s", second.Body.String())
	}
}

// A manual refresh of an empty result must actually ask the trackers even
// when a recent run recorded rows or an empty answer: the cache window exists
// for warm results, not for turning a refresh into an instant [].
func TestHandleTorrentsEmptyRefreshBypassesCache(t *testing.T) {
	tracker := &hookQuick{}
	s := &Server{
		Config: app.Config{LiveSearch: app.LiveSearchSettings{
			Enable: true, TimeoutMs: 300, CacheSeconds: 600,
		}},
		DB:           &fakeTorrentsDB{rows: func(storage.TorrentsParams) []storage.TorrentDetails { return nil }},
		cache:        newSearchCache(time.Minute, 100),
		liveOverride: map[string]quickSearcher{"nnmclub": tracker},
	}
	path := "/api/v1.0/torrents?search=" + url.QueryEscape("Новый фильм 2099")
	for i := 0; i < 2; i++ {
		rec := httptest.NewRecorder()
		s.handleTorrents(rec, httptest.NewRequest("GET", path, nil))
		if got := rec.Body.String(); got != "[]" {
			t.Fatalf("ответ %d = %q, ждали пустой массив", i+1, got)
		}
		waitLiveIdle(t, s)
	}
	if n := tracker.calls.Load(); n != 2 {
		t.Errorf("поиск по трекерам вызван %d раз, ждали 2 (обновление пустого списка не должно упираться в кэш)", n)
	}
}

// The Jackett JSON endpoint is the other path Lampa uses. It follows the same
// stale-while-revalidate rule and must not serve the old cached response once
// the background lookup has saved new rows.
func TestHandleJackettReturnsImmediateAndRefreshesInBackground(t *testing.T) {
	old := storage.TorrentDetails{"title": "Дюна (2021) BDRip 1080p", "name": "Дюна", "originalname": "Дюна", "relased": 2021, "url": "u1", "trackerName": "nnmclub", "magnet": "magnet:?xt=urn:btih:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}
	fresh := storage.TorrentDetails{"title": "Дюна (2021) WEB-DL 2160p", "name": "Дюна", "originalname": "Дюна", "relased": 2021, "url": "u2", "trackerName": "rutracker", "magnet": "magnet:?xt=urn:btih:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}
	var refreshed atomic.Bool
	db := &fakeJackettDB{rows: func(p storage.SearchParams) []storage.TorrentDetails {
		if refreshed.Load() {
			return []storage.TorrentDetails{old, fresh}
		}
		return []storage.TorrentDetails{old}
	}}
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseNow := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseNow()
	started := make(chan struct{})
	var startedOnce sync.Once
	tracker := funcQuick(func(ctx context.Context, _ string) (int, error) {
		startedOnce.Do(func() { close(started) })
		select {
		case <-release:
			refreshed.Store(true)
			return 1, nil
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	})
	s := &Server{
		Config: app.Config{LiveSearch: app.LiveSearchSettings{
			Enable: true, TimeoutMs: 2000, CacheSeconds: 600,
		}},
		DB:           db,
		cache:        newSearchCache(time.Minute, 100),
		liveOverride: map[string]quickSearcher{"nnmclub": tracker},
	}
	const path = "/api/v2.0/indexers/all/results?Query=Дюна&year=2021"
	first := httptest.NewRecorder()
	requestStarted := time.Now()
	s.handleJackett(first, httptest.NewRequest("GET", path, nil))
	if elapsed := time.Since(requestStarted); elapsed > 500*time.Millisecond {
		t.Fatalf("первый запрос Jackett ждал трекеры %s", elapsed)
	}
	var firstOut struct {
		Results []map[string]any `json:"Results"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &firstOut); err != nil {
		t.Fatal(err)
	}
	if len(firstOut.Results) != 1 || firstOut.Results[0]["Title"] != old["title"] {
		t.Fatalf("первый ответ = %+v, ждали текущую строку", firstOut)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("фоновый поиск Jackett не запущен при непустом индексе")
	}
	releaseNow()
	waitLiveIdle(t, s)

	second := httptest.NewRecorder()
	s.handleJackett(second, httptest.NewRequest("GET", path, nil))
	var secondOut struct {
		Results []map[string]any `json:"Results"`
	}
	if err := json.Unmarshal(second.Body.Bytes(), &secondOut); err != nil {
		t.Fatal(err)
	}
	if len(secondOut.Results) != 2 {
		t.Fatalf("второй ответ = %+v, ждали сохранённые фоновым поиском строки", secondOut)
	}
}

// A fresh Jackett row saved with relased=0 must appear even though Lampa asks
// with a year and the local index was empty: the empty-visible request waits
// for the live lookup and the soft read without the year surfaces it.
func TestHandleJackettYearQuerySeesFreshBackgroundRow(t *testing.T) {
	fresh := storage.TorrentDetails{"title": "Джозефина (2026) WEB-DL", "name": "Джозефина", "originalname": "Josephine", "relased": 0, "url": "u1", "trackerName": "nnmclub", "magnet": "magnet:?xt=urn:btih:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}
	var refreshed atomic.Bool
	db := &fakeJackettDB{rows: func(p storage.SearchParams) []storage.TorrentDetails {
		if !refreshed.Load() || p.Year > 0 {
			return nil
		}
		return []storage.TorrentDetails{fresh}
	}}
	tracker := &hookQuick{onCall: func() { refreshed.Store(true) }}
	s := &Server{
		Config: app.Config{LiveSearch: app.LiveSearchSettings{
			Enable: true, TimeoutMs: 2000, CacheSeconds: 600,
		}},
		DB:           db,
		cache:        newSearchCache(time.Minute, 100),
		liveOverride: map[string]quickSearcher{"nnmclub": tracker},
	}
	path := "/api/v2.0/indexers/all/results?Query=" + url.QueryEscape("Josephine") + "&title=" + url.QueryEscape("Джозефина") + "&year=2026"
	first := httptest.NewRecorder()
	s.handleJackett(first, httptest.NewRequest("GET", path, nil))
	var firstOut struct {
		Results []map[string]any `json:"Results"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &firstOut); err != nil {
		t.Fatal(err)
	}
	if len(firstOut.Results) != 1 || firstOut.Results[0]["Title"] != fresh["title"] {
		t.Fatalf("ответ = %+v, ждали свежую строку без года в этом же запросе", firstOut)
	}
	waitLiveIdle(t, s)
	if tracker.calls.Load() == 0 {
		t.Fatal("поиск по трекерам не запущен")
	}
}

type fakeQualitysDB struct {
	storage.Store
}

func (f *fakeQualitysDB) Qualitys(string, string, string, int, int) (map[string]map[int]storage.QualityRowJSON, error) {
	return map[string]map[int]storage.QualityRowJSON{}, nil
}

// Lampa's quality table is a title request too: it answers from the index at
// once and refreshes the title in the background.
func TestHandleQualitysTriggersBackgroundRefresh(t *testing.T) {
	tracker := &hookQuick{}
	s := &Server{
		Config: app.Config{LiveSearch: app.LiveSearchSettings{
			Enable: true, TimeoutMs: 2000, CacheSeconds: 600,
		}},
		DB:           &fakeQualitysDB{},
		liveOverride: map[string]quickSearcher{"nnmclub": tracker},
	}
	path := "/api/v1.0/qualitys?name=" + url.QueryEscape("Дюна") + "&originalname=" + url.QueryEscape("Dune")
	rec := httptest.NewRecorder()
	s.handleQualitys(rec, httptest.NewRequest("GET", path, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	waitLiveIdle(t, s)
	if tracker.calls.Load() == 0 {
		t.Fatal("qualitys не запустил фоновый поиск")
	}
}

// hintRecorder is a tracker that remembers the card filters it was asked with.
type hintRecorder struct {
	mu    sync.Mutex
	calls int
	hints []search.LiveSearchHint
}

func (h *hintRecorder) QuickSearch(ctx context.Context, query string) (int, error) {
	return h.QuickSearchHinted(ctx, query, search.LiveSearchHint{})
}

func (h *hintRecorder) QuickSearchHinted(_ context.Context, _ string, hint search.LiveSearchHint) (int, error) {
	h.mu.Lock()
	h.calls++
	h.hints = append(h.hints, hint.Normalized())
	h.mu.Unlock()
	return 1, nil
}

func (h *hintRecorder) snapshot() []search.LiveSearchHint {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]search.LiveSearchHint(nil), h.hints...)
}

// Lampa's movie card sends Query=Джентльмены&year=2019&is_serial=1. Without
// forwarding these filters the live search stored the newest 2026 series and
// the card stayed at the two rows that happened to be indexed earlier.
func TestJackettLiveSearchPassesCardHint(t *testing.T) {
	rec := &hintRecorder{}
	db := &fakeJackettDB{rows: func(storage.SearchParams) []storage.TorrentDetails { return nil }}
	s := &Server{
		Config:       app.Config{LiveSearch: app.LiveSearchSettings{Enable: true, TimeoutMs: 300, CacheSeconds: 600}},
		DB:           db,
		cache:        newSearchCache(time.Minute, 100),
		liveOverride: map[string]quickSearcher{"nnmclub": rec},
	}
	path := "/api/v2.0/indexers/all/results?Query=" + url.QueryEscape("Джентльмены") + "&year=2019&is_serial=1&Category[]=2000"
	req := httptest.NewRequest("GET", path, nil)
	recorder := httptest.NewRecorder()
	s.handleJackett(recorder, req)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", recorder.Code, recorder.Body.String())
	}
	hints := rec.snapshot()
	if len(hints) == 0 {
		t.Fatal("live search did not reach the hinted tracker")
	}
	if hints[0].Year != 2019 || hints[0].IsSerial != 1 {
		t.Fatalf("hint = %+v, want year=2019 is_serial=1", hints[0])
	}
}

// The same title as a 2019 film and as a 2026 series are separate lookups: a
// run that saved one must not make the live search skip the other.
func TestLiveSearchHintSeparatesCardQueries(t *testing.T) {
	rec := &hintRecorder{}
	s := liveServer(app.LiveSearchSettings{Enable: true, TimeoutMs: 2000, CacheSeconds: 600},
		map[string]quickSearcher{"nnmclub": rec})
	movie := search.LiveSearchHint{Year: 2019, IsSerial: 1}
	serial := search.LiveSearchHint{Year: 2026, IsSerial: 2}
	if !s.refreshLiveSearchHinted(movie, "Джентльмены") {
		t.Fatal("film lookup was not started")
	}
	waitLiveIdle(t, s)
	if !s.refreshLiveSearchHinted(serial, "Джентльмены") {
		t.Fatal("the same title as a series was suppressed by the film cache entry")
	}
	waitLiveIdle(t, s)
	if s.refreshLiveSearchHinted(serial, "Джентльмены") {
		t.Fatal("repeat of the same card hint bypassed the cache window")
	}
	hints := rec.snapshot()
	if len(hints) != 2 || hints[0] != movie || hints[1] != serial {
		t.Fatalf("tracker hints = %+v, want [%+v %+v]", hints, movie, serial)
	}
}

// The native endpoint has relased/year and type rather than is_serial; both
// reach the tracker as the same hint.
func TestHandleTorrentsPassesTypeHint(t *testing.T) {
	rec := &hintRecorder{}
	db := &fakeTorrentsDB{rows: func(storage.TorrentsParams) []storage.TorrentDetails { return nil }}
	s := &Server{
		Config:       app.Config{LiveSearch: app.LiveSearchSettings{Enable: true, TimeoutMs: 300, CacheSeconds: 600}},
		DB:           db,
		cache:        newSearchCache(time.Minute, 100),
		liveOverride: map[string]quickSearcher{"nnmclub": rec},
	}
	path := "/api/v1.0/torrents?search=" + url.QueryEscape("Джентльмены") + "&relased=2019&type=movie"
	recorder := httptest.NewRecorder()
	s.handleTorrents(recorder, httptest.NewRequest("GET", path, nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", recorder.Code, recorder.Body.String())
	}
	hints := rec.snapshot()
	if len(hints) == 0 || hints[0].Year != 2019 || hints[0].IsSerial != 1 {
		t.Fatalf("hints = %+v, want year=2019 is_serial=1", hints)
	}
}

// The quality table has only type, no year; it still narrows the live search
// to films so a series of the same name cannot crowd out the requested card.
func TestHandleQualitysPassesTypeHint(t *testing.T) {
	rec := &hintRecorder{}
	s := &Server{
		Config: app.Config{LiveSearch: app.LiveSearchSettings{
			Enable: true, TimeoutMs: 300, CacheSeconds: 600,
		}},
		DB:           &fakeQualitysDB{},
		liveOverride: map[string]quickSearcher{"nnmclub": rec},
	}
	path := "/api/v1.0/qualitys?name=" + url.QueryEscape("Джентльмены") + "&originalname=The+Gentlemen&type=movie"
	recorder := httptest.NewRecorder()
	s.handleQualitys(recorder, httptest.NewRequest("GET", path, nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", recorder.Code, recorder.Body.String())
	}
	waitLiveIdle(t, s)
	hints := rec.snapshot()
	if len(hints) == 0 || hints[0].IsSerial != 1 {
		t.Fatalf("hints = %+v, want is_serial=1 from type=movie", hints)
	}
}

// Server shutdown cancels in-flight live searches and Wait waits for their
// bookkeeping goroutine to finish.
func TestLiveSearchStopsOnServerShutdown(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	f := &fakeQuick{block: block}
	s := liveServer(app.LiveSearchSettings{Enable: true, TimeoutMs: 5000, CacheSeconds: 600},
		map[string]quickSearcher{"nnmclub": f})
	ctx, cancel := context.WithCancel(context.Background())
	s.SetBaseContext(ctx)
	done := make(chan struct{})
	go func() {
		s.liveSearch(context.Background(), "Дюна shutdown")
		close(done)
	}()
	deadline := time.Now().Add(time.Second)
	for f.calls.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("live search never reached the tracker")
		}
		time.Sleep(2 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("live search did not stop on server shutdown")
	}
	waited := make(chan struct{})
	go func() { s.Wait(); close(waited) }()
	select {
	case <-waited:
	case <-time.After(2 * time.Second):
		t.Fatal("Server.Wait did not wait for live search cleanup")
	}
}
