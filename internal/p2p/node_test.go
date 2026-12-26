package p2p

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anacrolix/dht/v2"
	"github.com/anacrolix/dht/v2/krpc"
	"github.com/anacrolix/torrent/metainfo"

	"jacorange/app"
)

// freeUDPPort returns a port the kernel just handed out. There is a window
// between closing the probe socket and the DHT server binding it, which is
// why the test retries New() instead of trusting the port blindly.
func freeUDPPort(t *testing.T) int {
	t.Helper()
	conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("probe udp: %v", err)
	}
	port := conn.LocalAddr().(*net.UDPAddr).Port
	_ = conn.Close()
	return port
}

func newTestEngine(t *testing.T, store Store) *Node {
	t.Helper()
	settings := app.P2PSettings{
		Enable:       true,
		ExternalAddr: "203.0.113.9:6881",
		StateDir:     t.TempDir(),
		Spider:       app.P2PSpiderSettings{Enable: true},
		Federation:   app.P2PFederationSettings{Enable: true},
	}
	// No network in a unit test: the routing table starts empty and bootstrap
	// is a no-op.
	noBootstrap := func() ([]dht.Addr, error) { return nil, nil }
	var n *Node
	var err error
	for i := 0; i < 5; i++ {
		settings.ListenPort = freeUDPPort(t)
		n, err = New(Config{
			Settings:  settings,
			Store:     store,
			Logf:      func(string, ...any) {},
			Bootstrap: noBootstrap,
		})
		if err == nil {
			break
		}
	}
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return n
}

func TestNewLoadsIndexAndReportsStatus(t *testing.T) {
	store := newFakeStore()
	h := hashOf(31)
	if _, err := store.UpsertRecords([]Record{{Btih: h, Title: "Фильм", Name: "Фильм"}}); err != nil {
		t.Fatal(err)
	}

	n := newTestEngine(t, store)
	defer n.Close()

	if !n.Known(h) {
		t.Fatal("an indexed info-hash is not in the RAM set after New")
	}
	st := n.Status()
	if st.KnownHashes != 1 {
		t.Errorf("KnownHashes = %d, want 1", st.KnownHashes)
	}
	if st.ListenAddr == "" {
		t.Error("status does not name the listen address")
	}
	if len(st.PublicKey) != 64 {
		t.Errorf("PublicKey = %q, want 64 hex chars", st.PublicKey)
	}
	if !strings.Contains(st.ExternalAddr, "203.0.113.9") {
		t.Errorf("ExternalAddr = %q", st.ExternalAddr)
	}

	// The JSON shape is what the settings page reads: keep the key names.
	b, err := json.Marshal(st)
	if err != nil {
		t.Fatalf("marshal status: %v", err)
	}
	for _, key := range []string{
		`"listen_addr"`, `"external_addr"`, `"public_key"`, `"node_id"`, `"routing_nodes"`,
		`"known_hashes"`, `"cached_peers"`, `"cached_hashes"`, `"inbound_queries"`,
		`"get_peers_asked"`, `"get_peers_private_denied"`, `"uptime"`, `"spider"`, `"federation"`,
	} {
		if !strings.Contains(string(b), key) {
			t.Errorf("status JSON lacks %s", key)
		}
	}
	if strings.Contains(string(b), `"private"`) {
		t.Errorf("status leaks internals: %s", b)
	}
}

// A private record must never be handed to a get_peers, and a hash nobody ever
// announced must not be either: the answer is the cached addresses and nothing
// more.
func TestPeerStoreOnlyServesCachedPeers(t *testing.T) {
	store := newFakeStore()
	n := newTestEngine(t, store)
	defer n.Close()

	h := hashOf(32)
	ih := metainfo.Hash(h)
	if got := n.peerStore.GetPeers(ih); len(got) != 0 {
		t.Fatalf("peer store claims peers for an unknown hash: %v", got)
	}
	ap := addrPort(t, "198.51.100.4:51413")
	n.peers.Add(h, ap)
	got := n.peerStore.GetPeers(ih)
	if len(got) != 1 {
		t.Fatalf("GetPeers = %v, want one address", got)
	}
	if got[0].Port != 51413 || got[0].IP.String() != "198.51.100.4" {
		t.Fatalf("GetPeers = %+v, want 198.51.100.4:51413", got[0])
	}

	// A private torrent is never answered, whatever the cache holds.
	n.known.Add(h, true)
	if got := n.peerStore.GetPeers(ih); len(got) != 0 {
		t.Fatalf("GetPeers for a private torrent = %v", got)
	}
}

// CheckPort must answer "unknown" rather than "closed" when there is nobody to
// ask: a fresh node cannot know how the internet sees it.
func TestCheckPortWithoutPeers(t *testing.T) {
	store := newFakeStore()
	n := newTestEngine(t, store)
	defer n.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	st := n.CheckPort(ctx)
	if st.ListenPort == 0 {
		t.Fatal("CheckPort did not name the listening port")
	}
	if st.ObservedAddr != "" {
		t.Fatalf("ObservedAddr = %q with an empty routing table", st.ObservedAddr)
	}
	if st.OK {
		t.Fatal("CheckPort reports OK without any evidence of reachability")
	}
	if st.Note == "" {
		t.Fatal("CheckPort gave no explanation")
	}
}

func TestFederationStatsReflectConfig(t *testing.T) {
	store := newFakeStore()
	n := newTestEngine(t, store)
	defer n.Close()

	st := n.Status().Federation
	if !st.PublishEnabled || !st.SubscribeEnabled {
		t.Fatalf("federation flags = %+v, want both enabled", st)
	}
	if st.Cursor != 0 || st.Peers != 0 {
		t.Fatalf("fresh node federation = %+v, want zero cursor and no peers", st)
	}
}

func TestNodeCloseIsIdempotent(t *testing.T) {
	store := newFakeStore()
	n := newTestEngine(t, store)
	if err := n.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := n.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

// The periodic routing save and the shutdown save share one temp file name.
// On a reload they fire back to back, and the second rename lost the file the
// first one had just written — logged as "no such file or directory" on every
// stop of the node.
func TestRoutingFileConcurrentSaves(t *testing.T) {
	dir := t.TempDir()
	rf := routingFile{path: filepath.Join(dir, "dht_routing.gob")}
	nodes := []krpc.NodeInfo{{Addr: krpc.NodeAddr{IP: net.IPv4(203, 0, 113, 9), Port: 6881}}}

	var wg sync.WaitGroup
	errs := make([]error, 16)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = rf.save(nodes)
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("save #%d: %v", i, err)
		}
	}
	if _, err := os.Stat(rf.path); err != nil {
		t.Fatalf("routing file missing: %v", err)
	}
	if _, err := os.Stat(rf.path + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("temp file left behind: %v", err)
	}
}

// A save that cannot write must report an error instead of hiding it: the
// path is the operator's, and a typo in routing_file has to be visible.
func TestRoutingFileSaveReportsBadPath(t *testing.T) {
	rf := routingFile{path: filepath.Join(t.TempDir(), "no-such-dir", "dht_routing.gob")}
	if err := rf.save(nil); err == nil {
		t.Fatal("save into a missing directory reported success")
	}
}

// The library's traversal seeds itself from the routing table and only falls
// back to the configured starting nodes when the table is empty, and its nodes
// never expire. A table holding addresses that have since died therefore walls
// the node off: the traversal pings the dead nodes, stalls with "context
// deadline exceeded" and the public routers are never contacted (measured
// live: 62 restored nodes, 0 good, 0 inbound queries).
//
// So bootstrap pings the routers itself first. Here the "router" and the dead
// entry are two more nodes on loopback, which keeps the test hermetic.
func TestBootstrapReachesRouterWithDeadTable(t *testing.T) {
	// A node that answered once and then went away: its entry stays in the
	// routing table forever, exactly like the ones restored from disk.
	dead := newTestEngine(t, newFakeStore())
	deadAddr := udpAddrOf(t, dead)

	router := newTestEngine(t, newFakeStore())
	defer router.Close()
	routerAddr := udpAddrOf(t, router)

	settings := app.P2PSettings{Enable: true, StateDir: t.TempDir(), ListenPort: freeUDPPort(t)}
	var logs []string
	var logsMu sync.Mutex
	n, err := New(Config{
		Settings: settings,
		Store:    newFakeStore(),
		Bootstrap: func() ([]dht.Addr, error) {
			return []dht.Addr{dht.NewAddr(routerAddr)}, nil
		},
		Logf: func(format string, args ...any) {
			logsMu.Lock()
			logs = append(logs, format)
			logsMu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer n.Close()

	if err := n.srv.AddNode(krpc.NodeInfo{Addr: krpc.NodeAddr{IP: deadAddr.IP, Port: deadAddr.Port}}); err != nil {
		t.Fatalf("AddNode: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for len(n.srv.Nodes()) == 0 && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	if len(n.srv.Nodes()) == 0 {
		t.Fatal("dead node never entered the table: the scenario is not set up")
	}
	_ = dead.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	n.bootstrap(ctx)

	for _, ni := range n.srv.Nodes() {
		if int(ni.Addr.Port) == routerAddr.Port {
			return
		}
	}
	logsMu.Lock()
	defer logsMu.Unlock()
	t.Fatalf("router %d is not in the table after bootstrap; log: %v", routerAddr.Port, logs)
}

func udpAddrOf(t *testing.T, n *Node) *net.UDPAddr {
	t.Helper()
	host, portStr, err := net.SplitHostPort(n.listenAddr)
	if err != nil {
		t.Fatalf("addr %q: %v", n.listenAddr, err)
	}
	port, _ := strconv.Atoi(portStr)
	ip := net.ParseIP(host)
	if ip == nil || ip.IsUnspecified() {
		ip = net.IPv4(127, 0, 0, 1)
	}
	return &net.UDPAddr{IP: ip, Port: port}
}

func TestNodeRunWaitsForSubsystemsOnCancel(t *testing.T) {
	store := newFakeStore()
	n := newTestEngine(t, store)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		n.Run(ctx)
		close(done)
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Node.Run did not return after context cancellation")
	}
	if err := n.Close(); err != nil {
		t.Fatalf("Close after Run: %v", err)
	}
}
