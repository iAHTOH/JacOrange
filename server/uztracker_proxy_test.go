package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"jacorange/app"
	"jacorange/core"
	"jacorange/storage"
)

type fakeUzTrackerDB struct {
	storage.Store
	rows []storage.TorrentDetails
}

func (f *fakeUzTrackerDB) FindByBTIH(context.Context, [20]byte) ([]storage.TorrentDetails, error) {
	return f.rows, nil
}

func TestUzTrackerProxyForwardsPasskey(t *testing.T) {
	const hashHex = "8f98d55ba202ef5cbf1f59725c2b41d88a9b4384"
	var sawUK atomic.Bool
	var sawPath atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/bt/announce.php" {
			t.Errorf("upstream path = %q", r.URL.Path)
		}
		sawPath.Store(r.URL.Path)
		if r.URL.Query().Get("uk") == "test-passkey" && len(r.URL.Query().Get("info_hash")) == 20 {
			sawUK.Store(true)
		}
		_, _ = w.Write([]byte("d8:completei1e10:incompletei0e5:peers0:6:peers60:e"))
	}))
	defer upstream.Close()

	raw := core.BuildMagnet(hashHex, "Doomsday",
		[]string{upstream.URL + "/bt/announce.php?uk=test-passkey"}, nil)
	s := &Server{
		Config: app.Config{UzTracker: app.TrackerSettings{Host: upstream.URL}},
		DB: &fakeUzTrackerDB{rows: []storage.TorrentDetails{{
			"trackerName": "uztracker",
			"magnet":      raw,
		}}},
	}
	hash, _ := core.DecodeBTIH(hashHex)
	path := uzTrackerAnnouncePath + "?info_hash=" + url.QueryEscape(string(hash[:])) +
		"&peer_id=-TR3000-123456789012&port=5555&event=started&compact=1"
	req := httptest.NewRequest("GET", path, nil)
	req.RemoteAddr = "172.18.0.2:5555"
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %q", rec.Code, rec.Body.String())
	}
	if !sawUK.Load() {
		t.Error("upstream did not receive the stored UzTracker passkey")
	}
	if !strings.Contains(rec.Body.String(), "8:completei1e") {
		t.Errorf("proxy changed the tracker response: %q", rec.Body.String())
	}
}

func TestUzTrackerProxyRejectsPublicClient(t *testing.T) {
	s := &Server{}
	req := httptest.NewRequest("GET", uzTrackerAnnouncePath, nil)
	req.RemoteAddr = "192.0.2.10:1234"
	rec := httptest.NewRecorder()
	s.handleUzTrackerAnnounce(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 for public client", rec.Code)
	}
}

func TestLampaMagnetAddsUzTrackerProxy(t *testing.T) {
	const hashHex = "8f98d55ba202ef5cbf1f59725c2b41d88a9b4384"
	s := &Server{Config: app.Config{UzTracker: app.TrackerSettings{Host: "https://uztracker.me"}}}
	req := httptest.NewRequest("GET", "http://10.16.88.3:9117/api/v1.0/torrents", nil)
	req.Host = "10.16.88.3:9117"

	uzItem := storage.TorrentDetails{
		"trackerName": "uztracker, nnmclub",
		"magnet":      "magnet:?xt=urn:btih:" + hashHex + "&tr=https%3A%2F%2Fuztracker.me%2Fbt%2Fannounce.php&x.pe=1.2.3.4%3A6881",
	}
	got := s.lampaMagnet(req, uzItem)
	if !strings.Contains(got, "http%3A%2F%2F10.16.88.3%3A9117%2Ftracker%2Fuztracker%2Fannounce") {
		t.Errorf("Lampa magnet did not get the UzTracker proxy: %q", got)
	}
	if !strings.Contains(got, "x.pe=1.2.3.4") {
		t.Errorf("Lampa magnet lost x.pe: %q", got)
	}
	other := storage.TorrentDetails{
		"trackerName": "nnmclub",
		"magnet":      "magnet:?xt=urn:btih:" + hashHex + "&tr=http%3A%2F%2Fbt.searchtor.to%2Fannounce",
	}
	if got := s.lampaMagnet(req, other); strings.Contains(got, "/tracker/uztracker/") {
		t.Errorf("non-UzTracker magnet got the proxy: %q", got)
	}
}

func TestDeadProbeMagnetUsesRawPasskey(t *testing.T) {
	const hashHex = "8f98d55ba202ef5cbf1f59725c2b41d88a9b4384"
	raw := core.BuildMagnet(hashHex, "x",
		[]string{"https://uztracker.me/bt/announce.php?uk=test-passkey"}, nil)
	s := &Server{
		Config: app.Config{UzTracker: app.TrackerSettings{Host: "https://uztracker.me"}},
		DB: &fakeUzTrackerDB{rows: []storage.TorrentDetails{{
			"trackerName": "uztracker",
			"magnet":      raw,
		}}},
	}
	clean := core.BuildMagnet(hashHex, "x",
		[]string{"https://uztracker.me/bt/announce.php", "http://bt02.nnm-club.cc:2710/announce"}, nil)
	got := s.deadProbeMagnet(context.Background(), clean)
	if !strings.Contains(got, "uk%3Dtest-passkey") && !strings.Contains(got, "uk=test-passkey") {
		t.Errorf("dead probe magnet did not get the raw UzTracker announce: %q", got)
	}
	if n := strings.Count(got, "uztracker.me"); n != 1 {
		t.Errorf("dead probe magnet has %d UzTracker trackers, want 1: %q", n, got)
	}
}
