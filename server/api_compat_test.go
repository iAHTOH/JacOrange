package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"jacorange/storage"
)

func TestConfReportsIdentityKeyAndVersion(t *testing.T) {
	s := newJobTestServer(t)
	s.Version.Version = "9.9.9"
	cfg := s.GetConfig()
	cfg.APIKey = "secret-key"
	s.UpdateConfig(cfg)
	h := s.Handler()

	for _, tc := range []struct {
		path   string
		header string
		want   bool
	}{
		{"/api/v1.0/conf", "", false},
		{"/api/v1.0/conf?apikey=secret-key", "", true},
		{"/api/v1.0/conf?apikey=wrong", "", false},
		{"/api/v1.0/conf", "X-Api-Key: secret-key", true},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		if tc.header != "" {
			parts := strings.SplitN(tc.header, ": ", 2)
			req.Header.Set(parts[0], parts[1])
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s → HTTP %d: %s", tc.path, rec.Code, rec.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body["jacred"] != true || body["configured"] != true || body["version"] != "9.9.9" || body["apikey"] != tc.want {
			t.Errorf("%s (%s) = %v, want apikey=%v", tc.path, tc.header, body, tc.want)
		}
	}
}

func TestTrackersAndJackettIndexersDiscovery(t *testing.T) {
	s := newJobTestServer(t)
	cfg := s.GetConfig()
	cfg.DisableTrackers = []string{"Mazepa"}
	s.UpdateConfig(cfg)
	h := s.Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1.0/trackers", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("trackers HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var trackers []string
	if err := json.Unmarshal(rec.Body.Bytes(), &trackers); err != nil {
		t.Fatalf("trackers JSON: %v (%s)", err, rec.Body.String())
	}
	foundRutracker, foundMazepa := false, false
	for _, name := range trackers {
		foundRutracker = foundRutracker || name == "rutracker"
		foundMazepa = foundMazepa || strings.EqualFold(name, "mazepa")
	}
	if !foundRutracker || foundMazepa {
		t.Fatalf("trackers = %v, want rutracker and no disabled mazepa", trackers)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v2.0/indexers", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("indexers HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var indexers []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &indexers); err != nil {
		t.Fatalf("indexers JSON: %v (%s)", err, rec.Body.String())
	}
	if len(indexers) == 0 || indexers[0]["id"] != "all" || indexers[0]["configured"] != true {
		t.Fatalf("indexers = %v, want all entry first", indexers)
	}
	for _, idx := range indexers {
		if strings.EqualFold(asString(idx["id"]), "mazepa") {
			t.Fatalf("disabled tracker mazepa is advertised: %v", indexers)
		}
	}
}

func seedCompatibilityRows(t *testing.T, s *Server) {
	t.Helper()
	key := s.DB.KeyDb("Фильм", "Film")
	bucket := map[string]storage.TorrentDetails{
		"https://selezen.example/movie": {
			"trackerName": "selezen", "types": []string{"movie"},
			"url": "https://selezen.example/movie", "title": "Фильм / Film (2026) BDRip 1080p",
			"name": "Фильм", "originalname": "Film", "relased": 2026,
			"magnet":  "magnet:?xt=urn:btih:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			"seasons": []int{1}, "size": int64(1024), "createTime": "2026-03-04T05:06:07Z",
		},
		"https://kinozal.example/serial": {
			"trackerName": "kinozal", "types": []string{"serial"},
			"url": "https://kinozal.example/serial", "title": "Фильм / Film (2026) S02E05 WEBRip",
			"name": "Фильм", "originalname": "Film", "relased": 2026,
			"magnet":  "magnet:?xt=urn:btih:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
			"seasons": []int{2}, "size": int64(2048), "createTime": "2026-03-04T05:06:07Z",
		},
	}
	if err := s.DB.SaveBucket(key, bucket, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
}

func TestJackettStatusHealthyAndArrayFilters(t *testing.T) {
	s := newJobTestServer(t)
	seedCompatibilityRows(t, s)
	h := s.Handler()

	ask := func(path string) string {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s → HTTP %d: %s", path, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	if n := countJackettResults(t, ask("/api/v2.0/indexers/status:healthy/results?Query=Фильм")); n != 2 {
		t.Fatalf("status:healthy returned %d rows, want 2", n)
	}
	body := ask("/api/v2.0/indexers/all/results?Query=" + url.QueryEscape("Фильм") + "&Category[]=5000")
	if n := countJackettResults(t, body); n != 1 || !strings.Contains(body, "kinozal") || strings.Contains(body, "selezen") {
		t.Fatalf("Category[]=5000 returned %d rows: %s", n, body)
	}
	body = ask("/api/v2.0/indexers/all/results?Query=" + url.QueryEscape("Фильм") + "&Tracker[]=selezen")
	if n := countJackettResults(t, body); n != 1 || !strings.Contains(body, "selezen") {
		t.Fatalf("Tracker[]=selezen returned %d rows: %s", n, body)
	}
}

func TestTorznabAndProwlarrSeasonAndBraceTokens(t *testing.T) {
	s := newJobTestServer(t)
	seedCompatibilityRows(t, s)
	h := s.Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/torznab/api?t=tvsearch&q="+url.QueryEscape("Фильм")+"&season=2", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("torznab HTTP %d: %s", rec.Code, rec.Body.String())
	}
	if body := rec.Body.String(); !strings.Contains(body, "S02E05") || strings.Contains(body, "BDRip 1080p") {
		t.Fatalf("season filter kept wrong rows: %s", body)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/search?query="+url.QueryEscape("Фильм {Season:2}"), nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("prowlarr HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var rows []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || !strings.Contains(asString(rows[0]["title"]), "S02E05") {
		t.Fatalf("prowlarr season token result = %v", rows)
	}
}

func TestTorznabSubtitleAttributes(t *testing.T) {
	s := &Server{}
	rec := sampleRecord()
	rec["ffprobe"] = []any{
		map[string]any{"codec_type": "subtitle", "tags": map[string]any{"language": "rus"}},
		map[string]any{"codec_type": "subtitle", "tags": map[string]any{"language": "eng"}},
		map[string]any{"codec_type": "subtitle", "tags": map[string]any{"language": "rus"}},
		map[string]any{"codec_type": "subtitle", "tags": map[string]any{"language": "und"}},
	}
	item := s.torznabItem(rec, false, "", false)
	if !strings.Contains(item, `<torznab:attr name="subs" value="Russian"/>`) ||
		!strings.Contains(item, `<torznab:attr name="subs" value="English"/>`) {
		t.Fatalf("subtitle attributes missing: %s", item)
	}
	if strings.Count(item, `name="subs"`) != 2 {
		t.Fatalf("subtitle attributes should be deduplicated and skip und: %s", item)
	}
}

func TestJackettResolvesIMDbID(t *testing.T) {
	cleanup := withMockAPI(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"status":"success","data":{"name":"Побег","original_name":"The Shawshank Redemption"}}`))
	})
	defer cleanup()

	s := newJobTestServer(t)
	key := s.DB.KeyDb("Побег", "The Shawshank Redemption")
	if err := s.DB.SaveBucket(key, map[string]storage.TorrentDetails{
		"https://rutracker.example/1": {
			"trackerName": "rutracker", "types": []string{"movie"},
			"url": "https://rutracker.example/1", "title": "Побег / The Shawshank Redemption (1994) BDRip 1080p",
			"name": "Побег", "originalname": "The Shawshank Redemption", "relased": 1994,
			"magnet": "magnet:?xt=urn:btih:cccccccccccccccccccccccccccccccccccccccc",
		},
	}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	h := s.Handler()
	for _, path := range []string{
		"/api/v2.0/indexers/all/results?query=tt0111161",
		"/torznab/api?t=moviesearch&imdbid=tt0111161",
		"/api/v1/search?query=" + urlQueryEscape("{ImdbId:tt0111161}"),
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "The Shawshank Redemption") {
			t.Fatalf("%s did not resolve the ID: HTTP %d %s", path, rec.Code, rec.Body.String())
		}
	}
}
