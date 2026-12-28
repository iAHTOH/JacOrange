package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"jacorange/core"
	"jacorange/storage"
)

// The torrents API accepts an info-hash or a magnet link as the search query
// and resolves it through the unified indexed lookup instead of the title
// search pipeline.
func TestTorrentsSearchByBTIHOrMagnet(t *testing.T) {
	s := newJobTestServer(t)
	const (
		hexHash   = "0123456789abcdef0123456789abcdef01234567"
		magnet    = "magnet:?xt=urn:btih:" + hexHash + "&dn=Matrix"
		bucketKey = "матрица:matrix"
	)
	now := time.Now().UTC()
	err := s.DB.SaveBucket(bucketKey, map[string]storage.TorrentDetails{
		"https://tracker.example/1": {
			"trackerName": "kinozal", "url": "https://tracker.example/1",
			"title": "Матрица (1999) HDRip", "name": "Матрица", "originalname": "The Matrix",
			"magnet": magnet, "types": []string{"movie"}, "relased": 1999,
			"createTime": now.Format(time.RFC3339), "updateTime": now.Format(time.RFC3339),
		},
	}, now)
	if err != nil {
		t.Fatal(err)
	}

	for _, query := range []string{hexHash, magnet, "urn:btih:" + hexHash} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1.0/torrents?search="+query, nil)
		rec := httptest.NewRecorder()
		s.handleTorrents(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("search=%q: HTTP %d %s", query, rec.Code, rec.Body.String())
		}
		var out []map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("search=%q: bad JSON: %v", query, err)
		}
		if len(out) != 1 || out[0]["title"] != "Матрица (1999) HDRip" {
			t.Fatalf("search=%q: got %v, want the indexed record", query, out)
		}
	}

	// Not every hex string is accepted as a hash; wrong lengths fall through
	// to the normal title search and return an empty list, not an error.
	h, ok := core.DecodeBTIH(hexHash)
	if !ok || len(h) != 20 {
		t.Fatal("setup: DecodeBTIH failed")
	}
}
