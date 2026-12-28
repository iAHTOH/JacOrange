package core

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

func bencodeFailure(reason string) string {
	return fmt.Sprintf("d14:failure reason%d:%se", len(reason), reason)
}

func TestProbeTrackerHealth(t *testing.T) {
	const hashHex = "0123456789abcdef0123456789abcdef01234567"

	cases := []struct {
		name   string
		status int
		body   string
		want   TrackerHealth
	}{
		{
			name:   "unregistered torrent is dead",
			status: http.StatusOK,
			body:   bencodeFailure("unregistered torrent"),
			want:   TrackerDead,
		},
		{
			// xbt returns this when the passkey is guest/dummy/revoked; a
			// live NNMClub torrent downloaded as a guest gets the same answer.
			name:   "unregistered torrent pass is an auth error, not dead",
			status: http.StatusOK,
			body:   bencodeFailure("unregistered torrent pass"),
			want:   TrackerUnknown,
		},
		{
			name:   "torrent not registered is dead",
			status: http.StatusOK,
			body:   bencodeFailure("Torrent not registered"),
			want:   TrackerDead,
		},
		{
			name:   "zero peers is dead",
			status: http.StatusOK,
			body:   "d8:completei0e10:incompletei0e5:peers0:6:peers60:e",
			want:   TrackerDead,
		},
		{
			name:   "peers and seeders is alive",
			status: http.StatusOK,
			body:   "d8:completei2e10:incompletei1e5:peers0:6:peers60:e",
			want:   TrackerAlive,
		},
		{
			name:   "non-empty compact peers is alive",
			status: http.StatusOK,
			body:   "d5:peers6:abcdefe",
			want:   TrackerAlive,
		},
		{
			name:   "passkey challenge is unknown",
			status: http.StatusOK,
			body:   bencodeFailure("Please LOG IN and RE-DOWNLOAD this torrent (passkey not found)"),
			want:   TrackerUnknown,
		},
		{
			name:   "http error is ignored",
			status: http.StatusBadGateway,
			body:   "upstream failed",
			want:   TrackerUnknown,
		},
		{
			name:   "non-bencode page is unknown",
			status: http.StatusOK,
			body:   "<html></html>",
			want:   TrackerUnknown,
		},
		{
			name:   "empty response is unknown",
			status: http.StatusOK,
			body:   "",
			want:   TrackerUnknown,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hash, _ := DecodeBTIH(hashHex)
			var mu sync.Mutex
			var gotHash, gotEvent string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				gotHash = r.URL.Query().Get("info_hash")
				gotEvent = r.URL.Query().Get("event")
				mu.Unlock()
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			magnet := BuildMagnet(hashHex, "test", []string{srv.URL + "/announce"}, nil)
			if got := ProbeTrackerHealth(context.Background(), magnet); got != tc.want {
				t.Fatalf("ProbeTrackerHealth = %v, want %v", got, tc.want)
			}
			mu.Lock()
			defer mu.Unlock()
			if gotHash != string(hash[:]) {
				t.Errorf("info_hash = %q, want raw 20 bytes", gotHash)
			}
			if gotEvent != "stopped" {
				t.Errorf("event = %q, want stopped", gotEvent)
			}
		})
	}
}

func TestProbeTrackerHealthAggregatesTrackers(t *testing.T) {
	const hashHex = "0123456789abcdef0123456789abcdef01234567"

	deadSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(bencodeFailure("unregistered torrent")))
	}))
	defer deadSrv.Close()
	aliveSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("d8:completei5e10:incompletei0e5:peers0:6:peers60:e"))
	}))
	defer aliveSrv.Close()

	// Один живой трекер важнее мёртвого: раздача не должна скрываться.
	both := BuildMagnet(hashHex, "test", []string{deadSrv.URL + "/a", aliveSrv.URL + "/b"}, nil)
	if got := ProbeTrackerHealth(context.Background(), both); got != TrackerAlive {
		t.Fatalf("dead+alive = %v, want TrackerAlive", got)
	}

	// UDP-трекер не опрашивается, поэтому отрицательный HTTP-ответ ещё не
	// доказывает, что раздачи нет.
	withUDP := BuildMagnet(hashHex, "test", []string{deadSrv.URL + "/a", "udp://opentor.net:6969"}, nil)
	if got := ProbeTrackerHealth(context.Background(), withUDP); got != TrackerUnknown {
		t.Fatalf("dead+udp = %v, want TrackerUnknown", got)
	}
}

func TestProbeTrackerHealthWithoutTrackers(t *testing.T) {
	magnet := BuildMagnet("0123456789abcdef0123456789abcdef01234567", "test", nil, nil)
	if got := ProbeTrackerHealth(context.Background(), magnet); got != TrackerUnknown {
		t.Fatalf("no trackers = %v, want TrackerUnknown", got)
	}
	if got := ProbeTrackerHealth(context.Background(), "magnet:?xt=urn:btih:not-a-hash"); got != TrackerUnknown {
		t.Fatalf("bad magnet = %v, want TrackerUnknown", got)
	}
}

func TestProbeTrackerHealthSkipsRetrackerLocal(t *testing.T) {
	// retracker.local не должен резолвиться и тем более влиять на вердикт.
	magnet := "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567" +
		"&tr=" + strings.ReplaceAll("http://retracker.local/announce", ":", "%3A")
	if got := ProbeTrackerHealth(context.Background(), magnet); got != TrackerUnknown {
		t.Fatalf("retracker.local = %v, want TrackerUnknown", got)
	}
}

func TestNNMClubPasskeyUsability(t *testing.T) {
	cases := []struct {
		raw  string
		want bool
	}{
		{"http://bt.searchtor.to/0123456789abcdef0123456789abcdef/announce", true},
		{"http://bt02.nnm-club.cc:2710/0123456789abcdef0123456789abcdef/announce", true},
		{"http://bt.searchtor.to/announce?uk=0123456789abcdef0123456789abcdef", true},
		{"http://bt.searchtor.to/ffffffff4f019e432076afabe3bca3fd/announce", false},
		{"http://bt.searchtor.to/ffffffffffffffffffffffffffffffff/announce", false},
		{"http://bt.searchtor.to/00000000000000000000000000000000/announce", false},
		{"http://bt.searchtor.to/announce", false},
		{"http://bt.searchtor.to/announce?uk=ffffffff4f019e432076afabe3bca3fd", false},
	}
	for _, c := range cases {
		u, err := url.Parse(c.raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := nnmclubHasUsablePasskey(u); got != c.want {
			t.Errorf("nnmclubHasUsablePasskey(%q) = %v, want %v", c.raw, got, c.want)
		}
		if c.want && !nnmclubTrackerHost(u.Hostname()) {
			t.Errorf("nnmclubTrackerHost(%q) = false", u.Hostname())
		}
	}
	if nnmclubTrackerHost("tracker.example") {
		t.Error("ordinary tracker was classified as NNMClub")
	}

	// A guest NNMClub magnet with only a dummy passkey must not be probed
	// (and must not be called dead) at all.
	magnet := BuildMagnet("419bb13194ca0b2866032d49ce1f24b4433ec3cc", "x",
		[]string{"http://bt.searchtor.to/ffffffff4f019e432076afabe3bca3fd/announce"}, nil)
	if got := ProbeTrackerHealth(context.Background(), magnet); got != TrackerUnknown {
		t.Fatalf("dummy NNMClub passkey verdict = %v, want TrackerUnknown", got)
	}
}
