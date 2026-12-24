package server

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"jacred/app"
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
	s := liveServer(app.LiveSearchSettings{Enable: false, TimeoutMs: 50}, map[string]quickSearcher{"rutor": f})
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
		map[string]quickSearcher{"rutor": f})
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
		map[string]quickSearcher{"rutor": f})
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
		map[string]quickSearcher{"rutor": f})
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
		map[string]quickSearcher{"rutor": f})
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
		map[string]quickSearcher{"rutor": f})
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
	rutorFake := &fakeQuick{}
	kinoFake := &fakeQuick{}
	s := liveServer(app.LiveSearchSettings{Enable: true, TimeoutMs: 2000, CacheSeconds: 600, Trackers: []string{"kinozal"}},
		map[string]quickSearcher{"rutor": rutorFake, "kinozal": kinoFake})
	s.liveSearch(context.Background(), "Дюна 3")
	if n := kinoFake.calls.Load(); n != 1 {
		t.Errorf("kinozal calls = %d, want 1", n)
	}
	if n := rutorFake.calls.Load(); n != 0 {
		t.Errorf("rutor was asked although livesearch.trackers excludes it (%d calls)", n)
	}
}

func TestLiveSearchIgnoresEmptyQuery(t *testing.T) {
	f := &fakeQuick{}
	s := liveServer(app.LiveSearchSettings{Enable: true, TimeoutMs: 100, CacheSeconds: 600},
		map[string]quickSearcher{"rutor": f})
	if s.liveSearch(context.Background(), "   ") {
		t.Error("an empty query started a lookup")
	}
	if n := f.calls.Load(); n != 0 {
		t.Errorf("tracker calls = %d, want 0", n)
	}
}
