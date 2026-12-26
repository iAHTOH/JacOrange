package server

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/anacrolix/dht/v2"

	"jacorange/app"
	"jacorange/internal/p2p"
	"jacorange/storage"
)

// p2pTestStore is the smallest Store the engine accepts: the admin endpoints
// only read and write peers, the rest is there because the interface says so.
type p2pTestStore struct {
	peers map[[32]byte]p2p.Peer
}

// freeUDPPortForTest hands out a port the kernel just freed.
func freeUDPPortForTest(t *testing.T) int {
	t.Helper()
	conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("probe udp: %v", err)
	}
	port := conn.LocalAddr().(*net.UDPAddr).Port
	_ = conn.Close()
	return port
}

func newP2PTestStore() *p2pTestStore { return &p2pTestStore{peers: map[[32]byte]p2p.Peer{}} }

func (s *p2pTestStore) UpsertRecords([]p2p.Record) (p2p.UpsertResult, error) {
	return p2p.UpsertResult{}, nil
}
func (s *p2pTestStore) InfoHashes(fn func(hash [20]byte, private bool) error) error { return nil }
func (s *p2pTestStore) KnownInfoHashes(hashes [][20]byte) ([]bool, error) {
	return make([]bool, len(hashes)), nil
}
func (s *p2pTestStore) FindByBTIH(context.Context, [20]byte) ([]storage.TorrentDetails, error) {
	return nil, nil
}
func (s *p2pTestStore) InfoHashCount() (int64, error)                 { return 0, nil }
func (s *p2pTestStore) FreshInfoHashes(limit int) ([][20]byte, error) { return nil, nil }
func (s *p2pTestStore) Delta(afterSeq int64, limit int) ([]p2p.Record, error) {
	return nil, nil
}
func (s *p2pTestStore) Peers(limit int) ([]p2p.Peer, error) {
	out := make([]p2p.Peer, 0, len(s.peers))
	for _, p := range s.peers {
		out = append(out, p)
	}
	return out, nil
}
func (s *p2pTestStore) UpsertPeer(p p2p.Peer) error {
	s.peers[p.PublicKey] = p
	return nil
}
func (s *p2pTestStore) DeletePeer(key []byte) error {
	if len(key) != 32 {
		return nil
	}
	var k [32]byte
	copy(k[:], key)
	delete(s.peers, k)
	return nil
}

// p2pTestServer builds a Server with a running engine. The node binds UDP on a
// free port and never bootstraps, so the test stays offline.
func p2pTestServer(t *testing.T, withNode bool) (*Server, *p2pTestStore) {
	t.Helper()
	store := newP2PTestStore()
	s := &Server{Config: app.Config{}}
	if !withNode {
		return s, store
	}
	settings := app.P2PSettings{
		Enable:       true,
		ExternalAddr: "203.0.113.9:6881",
		StateDir:     t.TempDir(),
	}
	var node *p2p.Node
	var err error
	for i := 0; i < 5; i++ {
		settings.ListenPort = freeUDPPortForTest(t)
		node, err = p2p.New(p2p.Config{
			Settings:  settings,
			Store:     store,
			Logf:      func(string, ...any) {},
			Bootstrap: func() ([]dht.Addr, error) { return nil, nil },
		})
		if err == nil {
			break
		}
	}
	if err != nil {
		t.Fatalf("p2p.New: %v", err)
	}
	t.Cleanup(func() { _ = node.Close() })
	s.SetP2P(node)
	return s, store
}

func doAdmin(t *testing.T, s *Server, method, target, body string, remote string) (int, map[string]any) {
	t.Helper()
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, target, nil)
	} else {
		r = httptest.NewRequest(method, target, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	}
	if remote != "" {
		r.RemoteAddr = remote
	}
	w := httptest.NewRecorder()
	switch {
	case strings.HasPrefix(target, "/admin/p2p/status"):
		s.handleAdminP2PStatus(w, r)
	case strings.HasPrefix(target, "/admin/p2p/portcheck"):
		s.handleAdminP2PPortCheck(w, r)
	case strings.HasPrefix(target, "/admin/p2p/peers"):
		s.handleAdminP2PPeers(w, r)
	default:
		t.Fatalf("unrouted target %s", target)
	}
	var out map[string]any
	if w.Body.Len() > 0 {
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("response is not JSON: %v (%s)", err, w.Body.String())
		}
	}
	return w.Code, out
}

// Every /admin/p2p/* endpoint is a local-only door, like the rest of /admin.
func TestAdminP2PRejectsNonLocalClients(t *testing.T) {
	s, _ := p2pTestServer(t, true)
	for _, tc := range []struct{ method, target, body string }{
		{"GET", "/admin/p2p/status", ""},
		{"POST", "/admin/p2p/portcheck", ""},
		{"GET", "/admin/p2p/peers", ""},
		{"POST", "/admin/p2p/peers", `{"public_key":"` + strings.Repeat("aa", 32) + `"}`},
		{"DELETE", "/admin/p2p/peers?public_key=" + strings.Repeat("aa", 32), ""},
	} {
		code, out := doAdmin(t, s, tc.method, tc.target, tc.body, "8.8.8.8:4444")
		if code != http.StatusForbidden {
			t.Errorf("%s %s from a public IP = %d, want 403", tc.method, tc.target, code)
		}
		if out["badip"] != true {
			t.Errorf("%s %s: body = %v, want badip", tc.method, tc.target, out)
		}
	}
}

// With the engine off the page must still get an answer it can render, and the
// reason has to name the setting to flip.
func TestAdminP2PStatusWithoutEngine(t *testing.T) {
	s, _ := p2pTestServer(t, false)
	code, out := doAdmin(t, s, "GET", "/admin/p2p/status", "", "127.0.0.1:1234")
	if code != http.StatusOK {
		t.Fatalf("status = %d, want 200", code)
	}
	if out["enabled"] != false {
		t.Fatalf("enabled = %v, want false", out["enabled"])
	}
	if reason, _ := out["reason"].(string); !strings.Contains(reason, "p2p.enable") {
		t.Errorf("reason = %q, want it to name p2p.enable", reason)
	}

	_, out = doAdmin(t, s, "GET", "/admin/p2p/peers", "", "127.0.0.1:1234")
	if out["enabled"] != false {
		t.Errorf("peers enabled = %v, want false", out["enabled"])
	}
	if peers, ok := out["peers"].([]any); !ok || len(peers) != 0 {
		t.Errorf("peers = %v, want an empty array (the page maps over it)", out["peers"])
	}

	code, out = doAdmin(t, s, "POST", "/admin/p2p/portcheck", "", "127.0.0.1:1234")
	if code != http.StatusOK || out["enabled"] != false {
		t.Errorf("portcheck with the engine off = %d %v", code, out)
	}
}

func TestAdminP2PPortCheckIsPostOnly(t *testing.T) {
	s, _ := p2pTestServer(t, true)
	code, _ := doAdmin(t, s, "GET", "/admin/p2p/portcheck", "", "127.0.0.1:1234")
	if code != http.StatusMethodNotAllowed {
		t.Fatalf("GET portcheck = %d, want 405", code)
	}
}

// The subscription table is edited through the same endpoint that lists it:
// POST adds or changes an entry, DELETE removes it.
func TestAdminP2PPeersLifecycle(t *testing.T) {
	s, store := p2pTestServer(t, true)
	key := strings.Repeat("ab", 32)

	code, out := doAdmin(t, s, "POST", "/admin/p2p/peers",
		`{"public_key":"`+key+`","name":"home","trust_level":2}`, "127.0.0.1:1234")
	if code != http.StatusOK || out["ok"] != true {
		t.Fatalf("add peer = %d %v", code, out)
	}
	if len(store.peers) != 1 {
		t.Fatalf("store has %d peers, want 1", len(store.peers))
	}
	for _, p := range store.peers {
		if p.Name != "home" || p.TrustLevel != 2 || !p.Active {
			t.Errorf("stored peer = %+v", p)
		}
		if p.ValidUntil.IsZero() {
			t.Error("an added subscription must carry a validity window")
		}
	}

	code, out = doAdmin(t, s, "GET", "/admin/p2p/peers", "", "127.0.0.1:1234")
	if code != http.StatusOK {
		t.Fatalf("list = %d", code)
	}
	list, _ := out["peers"].([]any)
	if len(list) != 1 {
		t.Fatalf("list = %v, want one peer", out["peers"])
	}
	row, _ := list[0].(map[string]any)
	if row["public_key"] != key || row["name"] != "home" {
		t.Errorf("row = %v", row)
	}
	if row["trust_level"].(float64) != 2 {
		t.Errorf("trust_level = %v, want 2", row["trust_level"])
	}

	// Trust levels are clamped rather than rejected: a typo must not turn into
	// "accept everything from anyone".
	code, _ = doAdmin(t, s, "POST", "/admin/p2p/peers",
		`{"public_key":"`+key+`","trust_level":99}`, "127.0.0.1:1234")
	if code != http.StatusOK {
		t.Fatalf("update = %d", code)
	}
	for _, p := range store.peers {
		if p.TrustLevel != 2 {
			t.Errorf("trust_level = %d, want it clamped to 2", p.TrustLevel)
		}
		if p.Name != "home" {
			t.Errorf("name was overwritten by a nameless update: %q", p.Name)
		}
	}

	code, out = doAdmin(t, s, "DELETE", "/admin/p2p/peers?public_key="+key, "", "127.0.0.1:1234")
	if code != http.StatusOK || out["ok"] != true {
		t.Fatalf("delete = %d %v", code, out)
	}
	if len(store.peers) != 0 {
		t.Fatalf("store still has %d peers", len(store.peers))
	}
}

func TestAdminP2PPeersRejectsBadInput(t *testing.T) {
	s, _ := p2pTestServer(t, true)
	for _, body := range []string{
		`{"public_key":""}`,
		`{"public_key":"zz"}`,
		`{"public_key":"abcd"}`,
		`not json`,
	} {
		code, out := doAdmin(t, s, "POST", "/admin/p2p/peers", body, "127.0.0.1:1234")
		if code != http.StatusBadRequest {
			t.Errorf("POST %s = %d, want 400", body, code)
		}
		if out["ok"] == true {
			t.Errorf("POST %s reported ok", body)
		}
	}
	code, _ := doAdmin(t, s, "DELETE", "/admin/p2p/peers?public_key=xyz", "", "127.0.0.1:1234")
	if code != http.StatusBadRequest {
		t.Errorf("DELETE with a bad key = %d, want 400", code)
	}
	code, _ = doAdmin(t, s, "PUT", "/admin/p2p/peers", "", "127.0.0.1:1234")
	if code != http.StatusMethodNotAllowed {
		t.Errorf("PUT = %d, want 405", code)
	}
}
