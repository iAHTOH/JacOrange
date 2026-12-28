package server

import (
	"bytes"
	"encoding/json"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"jacorange/app"
	"jacorange/internal/teststore"
	"jacorange/storage"
	"jacorange/tracks"
)

// Golden-тесты контрактов Lampa/Jackett/Torznab/sync/stats: фиксируют
// текущую форму и стабильные значения ответов, чтобы перенос логики в
// storage/search и удаление файлового бэкенда не меняли протокол.
var updateContractGolden = flag.Bool("update-contract-golden", false, "перезаписать golden-файлы контрактов API")

func newContractFixture(t *testing.T) http.Handler {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "Data", "temp"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := app.DefaultConfig()
	cfg.Auth.Enable = false
	cfg.OpenSync = true
	cfg.OpenSyncV1 = true
	cfg.LiveSearch.Enable = false
	cfg.MergeDuplicates = true

	db := teststore.New(cfg, filepath.Join(dir, "Data"))
	s := New(cfg, db, tracks.New(filepath.Join(dir, "Data")), "")

	matrixKey := db.KeyDb("Matrix", "Matrix")
	matrixBucket := map[string]storage.TorrentDetails{
		"https://selezen.example/t/1": {
			"trackerName":  "selezen",
			"types":        []string{"movie"},
			"url":          "https://selezen.example/t/1",
			"title":        "Matrix (1999) 1080p BDRip",
			"name":         "Matrix",
			"originalname": "Matrix",
			"_sn":          "matrix",
			"_so":          "matrix",
			"relased":      1999,
			"sizeName":     "2 GB",
			"magnet":       "magnet:?xt=urn:btih:1111111111111111111111111111111111111111&dn=Matrix",
			"sid":          10,
			"pir":          3,
			"createTime":   "2026-03-04T05:06:07Z",
			"updateTime":   "2026-03-04T05:06:07Z",
		},
		"https://kinozal.example/t/2": {
			"trackerName":  "kinozal",
			"types":        []string{"movie"},
			"url":          "https://kinozal.example/t/2",
			"title":        "Matrix (1999) 720p HDR",
			"name":         "Matrix",
			"originalname": "Matrix",
			"_sn":          "matrix",
			"_so":          "matrix",
			"relased":      1999,
			"sizeName":     "1 GB",
			"magnet":       "magnet:?xt=urn:btih:2222222222222222222222222222222222222222&dn=Matrix",
			"sid":          5,
			"pir":          1,
			"createTime":   "2026-03-03T05:06:07Z",
			"updateTime":   "2026-03-03T05:06:07Z",
		},
	}
	if err := db.SaveBucket(matrixKey, matrixBucket, time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}

	duneKey := db.KeyDb("Dune", "Dune")
	duneBucket := map[string]storage.TorrentDetails{
		"https://nnmclub.example/t/3": {
			"trackerName":  "nnmclub",
			"types":        []string{"movie"},
			"url":          "https://nnmclub.example/t/3",
			"title":        "Dune (2021) 2160p",
			"name":         "Dune",
			"originalname": "Dune",
			"_sn":          "dune",
			"_so":          "dune",
			"relased":      2021,
			"sizeName":     "4 GB",
			"magnet":       "magnet:?xt=urn:btih:3333333333333333333333333333333333333333&dn=Dune",
			"sid":          7,
			"pir":          2,
			"createTime":   "2026-03-02T05:06:07Z",
			"updateTime":   "2026-03-02T05:06:07Z",
		},
	}
	if err := db.SaveBucket(duneKey, duneBucket, time.Date(2026, 3, 3, 5, 6, 7, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	return s.Handler()
}

func doContractRequest(h http.Handler, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func canonicalContractJSON(t *testing.T, body []byte, normalize ...string) []byte {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("ответ не JSON: %v\n%s", err, body)
	}
	repl := map[string]bool{}
	for _, k := range normalize {
		repl[k] = true
	}
	var walk func(any) any
	walk = func(x any) any {
		switch v := x.(type) {
		case map[string]any:
			for k, val := range v {
				if repl[k] {
					v[k] = "<normalized>"
					continue
				}
				v[k] = walk(val)
			}
			return v
		case []any:
			for i := range v {
				v[i] = walk(v[i])
			}
			return v
		default:
			return v
		}
	}
	v = walk(v)
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		t.Fatalf("encode normalized JSON: %v", err)
	}
	return out.Bytes()
}

func assertContractGolden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", "contracts", name+".golden")
	if *updateContractGolden {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("нет golden-файла %s (запусти с -update-contract-golden): %v", path, err)
	}
	if !bytes.Equal(want, got) {
		t.Errorf("контракт %s изменился!\n--- want ---\n%s\n--- got ---\n%s", name, want, got)
	}
}

func TestAPIContractsGolden(t *testing.T) {
	h := newContractFixture(t)

	jsonCases := []struct {
		name      string
		path      string
		normalize []string
	}{
		{"conf", "/api/v1.0/conf", nil},
		{"torrents", "/api/v1.0/torrents?search=Matrix", nil},
		{"qualitys", "/api/v1.0/qualitys?name=Matrix&originalname=Matrix", nil},
		{"jackett_results", "/api/v2.0/indexers/selezen/results?q=Matrix", nil},
		{"prowlarr_search", "/api/v1/search?query=Matrix", []string{"age", "ageHours", "ageMinutes"}},
		{"sync_fdb", "/sync/fdb", nil},
		{"sync_fdb_torrents", "/sync/fdb/torrents?time=1&limit=10", nil},
		{"sync_torrents", "/sync/torrents?time=1&limit=10", nil},
		{"stats_db", "/stats/db?refresh=1", []string{"bytes", "collectedAt"}},
		{"lastupdatedb", "/lastupdatedb", nil},
		{"health", "/health", nil},
		{"version", "/version", []string{"buildDate"}},
	}
	for _, c := range jsonCases {
		t.Run(c.name, func(t *testing.T) {
			rec := doContractRequest(h, c.path)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s → HTTP %d: %s", c.path, rec.Code, rec.Body.String())
			}
			if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
				t.Errorf("%s Content-Type = %q, want application/json", c.path, ct)
			}
			if c.name == "stats_db" {
				var raw map[string]any
				if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
					t.Fatalf("decode stats/db: %v", err)
				}
				if b, ok := raw["bytes"].(float64); !ok || b <= 0 {
					t.Errorf("stats/db bytes = %v, want positive value on seeded file store", raw["bytes"])
				}
			}
			got := canonicalContractJSON(t, rec.Body.Bytes(), c.normalize...)
			assertContractGolden(t, c.name, got)
		})
	}

	xmlCases := []struct {
		name string
		path string
	}{
		{"torznab_caps", "/torznab/api?t=caps"},
		{"torznab_search", "/torznab/api?t=search&q=Matrix"},
	}
	for _, c := range xmlCases {
		t.Run(c.name, func(t *testing.T) {
			rec := doContractRequest(h, c.path)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s → HTTP %d: %s", c.path, rec.Code, rec.Body.String())
			}
			if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/xml") {
				t.Errorf("%s Content-Type = %q, want application/xml", c.path, ct)
			}
			assertContractGolden(t, c.name, rec.Body.Bytes())
		})
	}
}
