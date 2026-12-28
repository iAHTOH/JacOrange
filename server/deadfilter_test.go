package server

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"jacorange/app"
	"jacorange/core"
	"jacorange/storage"
)

const deadTestHash = "419bb13194ca0b2866032d49ce1f24b4433ec3cc"

func deadTestItems() []storage.TorrentDetails {
	magnet := core.BuildMagnet(deadTestHash, "Jumanji.Open.World.2026.TS.mp4",
		[]string{"http://bt02.nnm-club.cc:2710/announce"}, nil)
	return []storage.TorrentDetails{{
		"title":       "Джуманджи: Великий побег / Jumanji: Open World (2026) TSRip [H.264] [AD]",
		"name":        "Джуманджи: Великий побег",
		"trackerName": "nnmclub",
		"magnet":      magnet,
		"url":         "https://nnmclub.to/forum/viewtopic.php?t=1906763",
	}}
}

func TestDeadTorrentFilterHidesAfterBackgroundProbe(t *testing.T) {
	s := &Server{}
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var calls atomic.Int32
	s.dead.probe = func(context.Context, string) core.TrackerHealth {
		calls.Add(1)
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
		return core.TrackerDead
	}

	items := deadTestItems()
	first := s.filterDeadTorrents(items)
	if len(first) != 1 {
		t.Fatalf("first pass = %d rows, want 1 (проверка асинхронная)", len(first))
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("фоновая проверка не запустилась")
	}
	// Пока проверка идёт, строка остаётся в выдаче: фильтр не должен
	// задерживать первый ответ Lampa.
	if second := s.filterDeadTorrents(items); len(second) != 1 {
		t.Fatalf("in-flight pass = %d rows, want 1", len(second))
	}
	close(release)
	s.Wait()

	if third := s.filterDeadTorrents(items); len(third) != 0 {
		t.Fatalf("after dead verdict = %d rows, want 0", len(third))
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("probe calls = %d, want 1 (вердикт закэширован)", n)
	}
}

func TestDeadTorrentFilterKeepsAliveAndUnknown(t *testing.T) {
	for _, verdict := range []core.TrackerHealth{core.TrackerAlive, core.TrackerUnknown} {
		s := &Server{}
		var calls atomic.Int32
		s.dead.probe = func(context.Context, string) core.TrackerHealth {
			calls.Add(1)
			return verdict
		}
		items := deadTestItems()
		if got := s.filterDeadTorrents(items); len(got) != 1 {
			t.Fatalf("verdict %v: first pass = %d rows, want 1", verdict, len(got))
		}
		s.Wait()
		if got := s.filterDeadTorrents(items); len(got) != 1 {
			t.Fatalf("verdict %v: second pass = %d rows, want 1", verdict, len(got))
		}
		if got := s.filterDeadTorrents(items); len(got) != 1 {
			t.Fatalf("verdict %v: cached pass = %d rows, want 1", verdict, len(got))
		}
		if n := calls.Load(); n != 1 {
			t.Errorf("verdict %v: probe calls = %d, want 1", verdict, n)
		}
	}
}

func TestDeadTorrentFilterRecheckCanRestore(t *testing.T) {
	s := &Server{}
	var verdict atomic.Int32
	verdict.Store(int32(core.TrackerDead))
	s.dead.probe = func(context.Context, string) core.TrackerHealth {
		return core.TrackerHealth(verdict.Load())
	}
	items := deadTestItems()

	s.filterDeadTorrents(items)
	s.Wait()
	if got := s.filterDeadTorrents(items); len(got) != 0 {
		t.Fatalf("after dead verdict = %d rows, want 0", len(got))
	}

	// Истекаем TTL и просим перепроверку: пока она идёт, строка всё ещё
	// скрыта; живой ответ возвращает её.
	hash, _, _ := core.ParseMagnet(items[0]["magnet"].(string))
	s.dead.mu.Lock()
	e := s.dead.entries[hash]
	e.nextCheck = time.Now().Add(-time.Second)
	s.dead.entries[hash] = e
	s.dead.mu.Unlock()
	verdict.Store(int32(core.TrackerAlive))

	if got := s.filterDeadTorrents(items); len(got) != 0 {
		t.Fatalf("during recheck = %d rows, want 0", len(got))
	}
	s.Wait()
	if got := s.filterDeadTorrents(items); len(got) != 1 {
		t.Fatalf("after alive recheck = %d rows, want 1", len(got))
	}
}

// A dead row hidden by the filter must not turn the refresh into an instant
// empty answer: the request waits for a forced live lookup and returns its
// fresh visible rows in the same response.
func TestHandleTorrentsDeadRowEmptyTriggersLiveSearch(t *testing.T) {
	deadRow := deadTestItems()[0]
	fresh := storage.TorrentDetails{
		"title": "Джуманджи: Великий побег (2026) WEB-DL", "name": "Джуманджи",
		"originalname": "Jumanji", "relased": 2026, "url": "u2", "trackerName": "uztracker",
	}
	var refreshed atomic.Bool
	db := &fakeTorrentsDB{rows: func(storage.TorrentsParams) []storage.TorrentDetails {
		if refreshed.Load() {
			return []storage.TorrentDetails{deadRow, fresh}
		}
		return []storage.TorrentDetails{deadRow}
	}}
	s := &Server{
		Config: app.Config{LiveSearch: app.LiveSearchSettings{
			Enable: true, TimeoutMs: 2000, CacheSeconds: 600,
		}},
		DB: db,
		liveOverride: map[string]quickSearcher{"kinozal": &hookQuick{
			onCall: func() { refreshed.Store(true) },
		}},
	}
	hash, _, _ := core.ParseMagnet(deadRow["magnet"].(string))
	s.dead.mu.Lock()
	s.dead.entries = map[string]deadTorrentEntry{
		hash: {dead: true, nextCheck: time.Now().Add(time.Hour)},
	}
	s.dead.mu.Unlock()

	rec := httptest.NewRecorder()
	s.handleTorrents(rec, httptest.NewRequest("GET", "/api/v1.0/torrents?search=Джуманджи", nil))
	var out []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 || out[0]["title"] != fresh["title"] {
		t.Fatalf("ответ = %v, ждали свежую строку после поиска по трекерам", out)
	}
	waitLiveIdle(t, s)
}

// A stored magnet that gained trackers after live-search enrichment must be
// re-probed immediately instead of keeping the old Unknown verdict for five
// minutes.
func TestDeadTorrentFilterReprobesWhenMagnetTrackersChange(t *testing.T) {
	s := &Server{}
	var calls atomic.Int32
	s.dead.probe = func(context.Context, string) core.TrackerHealth {
		calls.Add(1)
		return core.TrackerDead
	}
	hash, _, _ := core.ParseMagnet(deadTestItems()[0]["magnet"].(string))
	s.dead.mu.Lock()
	s.dead.entries = map[string]deadTorrentEntry{hash: {
		dead:      false,
		nextCheck: time.Now().Add(time.Hour),
		sig:       "http://old.example/announce",
	}}
	s.dead.mu.Unlock()

	items := deadTestItems()
	if got := s.filterDeadTorrents(items); len(got) != 1 {
		t.Fatalf("first pass = %d rows, want 1", len(got))
	}
	s.Wait()
	if got := s.filterDeadTorrents(items); len(got) != 0 {
		t.Fatalf("after re-probe = %d rows, want 0", len(got))
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("probe calls = %d, want 1", n)
	}
}

func TestHandleTorrentsFiltersDeadOnNextRequest(t *testing.T) {
	row := deadTestItems()[0]
	db := &fakeTorrentsDB{rows: func(storage.TorrentsParams) []storage.TorrentDetails {
		return []storage.TorrentDetails{row}
	}}
	s := &Server{
		Config: app.Config{LiveSearch: app.LiveSearchSettings{
			Enable: true, TimeoutMs: 300, CacheSeconds: 600,
		}},
		DB:           db,
		liveOverride: map[string]quickSearcher{},
	}
	s.dead.probe = func(context.Context, string) core.TrackerHealth {
		return core.TrackerDead
	}

	first := httptest.NewRecorder()
	s.handleTorrents(first, httptest.NewRequest("GET", "/api/v1.0/torrents?search=Джуманджи", nil))
	var firstOut []map[string]any
	if err := json.Unmarshal(first.Body.Bytes(), &firstOut); err != nil {
		t.Fatal(err)
	}
	if len(firstOut) != 1 {
		t.Fatalf("first response = %d rows, want 1", len(firstOut))
	}
	s.Wait()

	second := httptest.NewRecorder()
	s.handleTorrents(second, httptest.NewRequest("GET", "/api/v1.0/torrents?search=Джуманджи", nil))
	var secondOut []map[string]any
	if err := json.Unmarshal(second.Body.Bytes(), &secondOut); err != nil {
		t.Fatal(err)
	}
	if len(secondOut) != 0 {
		t.Fatalf("second response = %d rows, want 0 (мёртвый торрент скрыт)", len(secondOut))
	}
}
