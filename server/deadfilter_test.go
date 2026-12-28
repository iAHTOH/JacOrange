package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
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

func castroTestRow(hash, title, tracker, urlv string) storage.TorrentDetails {
	return storage.TorrentDetails{
		"title":        title,
		"name":         "Убить Кастро",
		"originalname": "Killing Castro",
		"relased":      2026,
		"types":        []string{"movie"},
		"trackerName":  tracker,
		"url":          urlv,
		"magnet":       "magnet:?xt=urn:btih:" + hash,
		"size":         float64(1024),
		"createTime":   "2026-12-28T09:00:00Z",
		"updateTime":   "2026-12-28T09:00:00Z",
	}
}

func seedCastroRows(t *testing.T, s *Server, rows []storage.TorrentDetails, dead map[string]bool) {
	t.Helper()
	cfg := s.GetConfig()
	cfg.LiveSearch.Enable = true
	cfg.Torznab.Enable = true
	s.UpdateConfig(cfg)

	key := s.DB.KeyDb("Убить Кастро", "Killing Castro")
	bucket := map[string]storage.TorrentDetails{}
	for _, row := range rows {
		bucket[asString(row["url"])] = row
	}
	if err := s.DB.SaveBucket(key, bucket, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	s.dead.mu.Lock()
	if s.dead.entries == nil {
		s.dead.entries = make(map[string]deadTorrentEntry)
	}
	for _, row := range rows {
		hash, _, trackers := core.ParseMagnet(asString(row["magnet"]))
		s.dead.entries[hash] = deadTorrentEntry{
			dead:      dead[hash],
			nextCheck: time.Now().Add(time.Hour),
			sig:       strings.Join(trackers, "\x00"),
		}
	}
	s.dead.mu.Unlock()
}

// A verdict opening on Lampa must also remove the row from Torznab and
// Prowlarr: clients there saw the same dead hash forever.
func TestTorznabAndProwlarrHideDeadRowsWithLiveSearch(t *testing.T) {
	const deadHash = "98f90fcab630712ffecc9ccec5d6caa81aadad49"
	row := castroTestRow(deadHash, "Убить Кастро / Killing Castro (2026) WEB-DLRip [H.264] [MVO]", "nnmclub", "https://nnmclub.to/forum/viewtopic.php?t=1906838")

	s := newJobTestServer(t)
	seedCastroRows(t, s, []storage.TorrentDetails{row}, map[string]bool{deadHash: true})
	h := s.Handler()

	for _, path := range []string{
		"/torznab/api?t=search&q=" + url.QueryEscape("Убить Кастро"),
		"/api/v1/search?query=" + url.QueryEscape("Убить Кастро"),
	} {
		for attempt := 1; attempt <= 2; attempt++ {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("%s attempt %d: HTTP %d: %s", path, attempt, rec.Code, rec.Body.String())
			}
			if rec.Header().Get("X-Cache") == "HIT" {
				t.Fatalf("%s attempt %d was served from a cache containing dead rows", path, attempt)
			}
			if body := rec.Body.String(); strings.Contains(body, deadHash) || strings.Contains(body, "WEB-DLRip [H.264] [MVO]") {
				t.Fatalf("%s attempt %d still returned the dead torrent:\n%s", path, attempt, body)
			}
		}
	}
}

func TestQualitysFiltersDeadTorrentRows(t *testing.T) {
	const (
		deadHash  = "419bb13194ca0b2866032d49ce1f24b4433ec3cc"
		aliveHash = "0123456789abcdef0123456789abcdef01234567"
	)
	deadRow := castroTestRow(deadHash, "Убить Кастро / Killing Castro (2026) WEB-DLRip", "nnmclub", "https://nnmclub.to/forum/viewtopic.php?t=1")
	aliveRow := castroTestRow(aliveHash, "Убить Кастро / Killing Castro (2026) WEB-DL 1080p", "rutracker", "https://rutracker.org/forum/viewtopic.php?t=2")

	s := newJobTestServer(t)
	seedCastroRows(t, s, []storage.TorrentDetails{deadRow, aliveRow}, map[string]bool{deadHash: true, aliveHash: false})
	cfg := s.GetConfig()
	cfg.LiveSearch.Trackers = []string{"nnmclub"}
	s.UpdateConfig(cfg)
	s.liveOverride = map[string]quickSearcher{"nnmclub": &fakeQuick{}}

	rec := httptest.NewRecorder()
	path := "/api/v1.0/qualitys?name=" + url.QueryEscape("Убить Кастро") + "&originalname=" + url.QueryEscape("Killing Castro")
	s.handleQualitys(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("qualitys HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var out map[string]map[string]storage.QualityRowJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("qualitys is not JSON: %v (%s)", err, rec.Body.String())
	}
	row, ok := out["убитькастро:killingcastro"]["2026"]
	if !ok {
		t.Fatalf("qualitys response missing the title: %s", rec.Body.String())
	}
	if len(row.Qualitys) != 1 || row.Qualitys[0] != 1080 {
		t.Fatalf("qualitys = %v, want only the alive 1080p row", row.Qualitys)
	}
	s.Wait()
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
