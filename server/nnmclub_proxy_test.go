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

func TestNNMClubProxyForwardsPasskey(t *testing.T) {
	t.Setenv(NNMClubPasskeyEnv, "test-passkey")
	oldBase := nnmclubAnnounceBase
	nnmclubAnnounceBase = ""
	defer func() { nnmclubAnnounceBase = oldBase }()

	var sawPass atomic.Bool
	var sawRawQuery atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/test-passkey/announce" {
			t.Errorf("upstream path = %q, want /test-passkey/announce", r.URL.Path)
		}
		if len(r.URL.Query().Get("info_hash")) == 20 &&
			strings.Contains(r.URL.RawQuery, "info_hash=%41%9B") {
			sawPass.Store(true)
		}
		sawRawQuery.Store(r.URL.RawQuery)
		_, _ = w.Write([]byte("d8:completei87e10:incompletei4e5:peers0:6:peers60:e"))
	}))
	defer upstream.Close()
	nnmclubAnnounceBase = upstream.URL

	s := &Server{}
	path := nnmclubAnnouncePath +
		"?info_hash=%41%9B%B11%94%CA%0B%28f%03-I%CE%1F%24%B4C%3E%C3%CC" +
		"&peer_id=-TR3000-123456789012&port=5555&event=started&compact=1"
	req := httptest.NewRequest("GET", path, nil)
	req.RemoteAddr = "172.18.0.2:5555"
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %q", rec.Code, rec.Body.String())
	}
	if !sawPass.Load() {
		t.Errorf("upstream did not get the passkey path and raw info_hash; raw query = %v", sawRawQuery.Load())
	}
	if !strings.Contains(rec.Body.String(), "8:completei87e") {
		t.Errorf("proxy changed the tracker response: %q", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "test-passkey") {
		t.Errorf("proxy response leaked the passkey: %q", rec.Body.String())
	}
}

func TestNNMClubProxyRejectsPublicAndNoPasskey(t *testing.T) {
	s := &Server{}
	req := httptest.NewRequest("GET", nnmclubAnnouncePath+"?info_hash=x", nil)
	req.RemoteAddr = "192.0.2.10:1234"
	rec := httptest.NewRecorder()
	s.handleNNMClubAnnounce(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("public client status = %d, want 403", rec.Code)
	}

	t.Setenv(NNMClubPasskeyEnv, "")
	req = httptest.NewRequest("GET", nnmclubAnnouncePath+"?info_hash=x", nil)
	req.RemoteAddr = "172.18.0.2:5555"
	rec = httptest.NewRecorder()
	s.handleNNMClubAnnounce(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing passkey status = %d, want 404", rec.Code)
	}
}

func TestLampaMagnetAddsNNMClubProxyWhenPasskeySet(t *testing.T) {
	const hashHex = "419bb13194ca0b2866032d49ce1f24b4433ec3cc"
	req := httptest.NewRequest("GET", "http://10.16.88.3:9117/api/v1.0/torrents", nil)
	req.Host = "10.16.88.3:9117"

	t.Setenv(NNMClubPasskeyEnv, "test-passkey")
	s := &Server{}
	item := storage.TorrentDetails{
		"trackerName": "nnmclub, kinozal",
		"magnet":      "magnet:?xt=urn:btih:" + hashHex + "&tr=http%3A%2F%2Fbt.searchtor.to%2Fannounce&x.pe=1.2.3.4%3A6881",
	}
	got := s.lampaMagnet(req, item)
	if !strings.Contains(got, "tracker%2Fnnmclub%2Fannounce") &&
		!strings.Contains(got, "tracker/nnmclub/announce") {
		t.Errorf("Lampa magnet did not get the NNMClub proxy: %q", got)
	}
	if strings.Contains(got, "test-passkey") {
		t.Errorf("Lampa magnet leaked the passkey: %q", got)
	}
	if !strings.Contains(got, "x.pe=1.2.3.4") {
		t.Errorf("Lampa magnet lost x.pe: %q", got)
	}

	// Without the env passkey nothing is appended.
	t.Setenv(NNMClubPasskeyEnv, "")
	if got := s.lampaMagnet(req, item); strings.Contains(got, "/tracker/nnmclub/") {
		t.Errorf("magnet got NNMClub proxy without passkey: %q", got)
	}
}

func TestDeadProbeMagnetUsesNNMClubPasskey(t *testing.T) {
	const hashHex = "419bb13194ca0b2866032d49ce1f24b4433ec3cc"
	t.Setenv(NNMClubPasskeyEnv, "test-passkey")
	oldBase := nnmclubAnnounceBase
	nnmclubAnnounceBase = "http://bt.searchtor.to"
	defer func() { nnmclubAnnounceBase = oldBase }()

	s := &Server{Config: app.Config{}}
	clean := core.BuildMagnet(hashHex, "x", []string{
		"http://bt.searchtor.to/announce",
		"http://tracker.internetwarriors.net:1337/announce",
	}, nil)
	got := s.deadProbeMagnet(context.Background(), clean)
	if !strings.Contains(got, url.QueryEscape("http://bt.searchtor.to/test-passkey/announce")) &&
		!strings.Contains(got, "bt.searchtor.to/test-passkey/announce") {
		t.Errorf("dead probe magnet did not get the NNMClub passkey announce: %q", got)
	}
	if !strings.Contains(got, "tracker.internetwarriors.net") {
		t.Errorf("dead probe magnet lost the public tracker: %q", got)
	}
}
