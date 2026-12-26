package p2p

import (
	"context"
	"encoding/hex"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/anacrolix/dht/v2"
	"github.com/anacrolix/dht/v2/krpc"
	"github.com/anacrolix/dht/v2/peer-store"
	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"

	"jacorange/app"
)

// Config is what the engine needs from the application: where to persist
// state, where to write records and how to log.
type Config struct {
	Settings app.P2PSettings
	Store    Store
	Logf     func(format string, args ...any)
	// StunServers overrides the public STUN list (tests, air-gapped setups).
	StunServers []string
	// Bootstrap resolves the DHT starting nodes. Nil means the public routers;
	// tests replace it so they never touch the internet.
	Bootstrap func() ([]dht.Addr, error)
}

// Node is the running P2P participant: a DHT server on p2p.listen_port, the
// peer cache behind get_peers, the ut_metadata spider and the BEP 44
// federation, all sharing one torrent client.
type Node struct {
	cfg  Config
	logf func(string, ...any)

	stateDir   string
	starting   func() ([]dht.Addr, error) // public routers, resolved
	conn       net.PacketConn
	srv        *dht.Server
	peers      *peerCache
	known      *knownSet
	key        *NodeKey
	client     *torrent.Client
	spider     *Spider
	fed        *Federation
	peerStore  *dhtPeerStore
	listenAddr string

	extAddr atomic.Pointer[netip.AddrPort]

	inbound     atomic.Int64
	inboundLast atomic.Int64 // unix nanos
	inboundHash atomic.Int64 // get_peers/announce_peer queries seen

	routing routingFile

	started time.Time
}

// dhtPeerStore adapts the in-memory peer cache to the interface the DHT server
// calls: it stores what nodes announce to us and answers the get_peers queries
// our clients send.
type dhtPeerStore struct {
	c      *peerCache
	priv   func([20]byte) bool
	asked  atomic.Int64
	denied atomic.Int64
}

func (d *dhtPeerStore) AddPeer(ih metainfo.Hash, addr krpc.NodeAddr) {
	var h [20]byte
	copy(h[:], ih[:])
	ip4 := addr.IP.To4()
	if ip4 == nil || addr.Port <= 0 || addr.Port > 65535 {
		return
	}
	d.c.Add(h, netip.AddrPortFrom(netip.AddrFrom4([4]byte(ip4)), uint16(addr.Port)))
}

func (d *dhtPeerStore) GetPeers(ih metainfo.Hash) []krpc.NodeAddr {
	var h [20]byte
	copy(h[:], ih[:])
	d.asked.Add(1)
	// A private torrent's peers exist only on its tracker. Answering a DHT
	// query for it would leak who is seeding it, so the reply is empty.
	if d.priv != nil && d.priv(h) {
		d.denied.Add(1)
		return nil
	}
	addrs := d.c.Get(h)
	if len(addrs) == 0 {
		return nil
	}
	out := make([]krpc.NodeAddr, 0, len(addrs))
	for _, a := range addrs {
		out = append(out, krpc.NodeAddr{IP: net.IP(a.Addr().AsSlice()), Port: int(a.Port())})
	}
	return out
}

// New starts the engine: it opens the UDP socket, brings the DHT server up,
// loads the index into RAM and prepares the spider and the federation.
func New(cfg Config) (*Node, error) {
	if cfg.Store == nil {
		return nil, fmt.Errorf("p2p: no store")
	}
	logf := cfg.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	stateDir := cfg.Settings.StateDirPath()
	port := cfg.Settings.ListenPortOr()

	n := &Node{
		cfg:      cfg,
		logf:     logf,
		stateDir: stateDir,
		routing:  routingFile{path: routingTablePath(cfg.Settings, stateDir)},
		peers:    newPeerCache(cfg.Settings.CacheSize(), 2*time.Hour),
		known:    newKnownSet(),
		started:  time.Now(),
	}
	for _, sub := range []string{"", "bundles"} {
		if err := os.MkdirAll(filepath.Join(stateDir, sub), 0o755); err != nil {
			return nil, fmt.Errorf("p2p: state dir: %w", err)
		}
	}
	key, err := LoadOrCreateKey(filepath.Join(stateDir, "node.key"))
	if err != nil {
		return nil, fmt.Errorf("p2p: node key: %w", err)
	}
	n.key = key

	if err := n.loadKnown(); err != nil {
		return nil, fmt.Errorf("p2p: load index: %w", err)
	}

	ext := n.configuredExternalAddr()
	if !ext.IsValid() {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		if a, err := ExternalAddr(ctx, cfg.StunServers); err == nil {
			// STUN reports the port the NAT gave an ephemeral socket; the IP is
			// what matters here (BEP 42 hashes it into the node id).
			ext = netip.AddrPortFrom(a.Addr(), uint16(port))
			logf("p2p: STUN reports external address %s", a)
		}
		cancel()
	}
	if ext.IsValid() {
		n.extAddr.Store(&ext)
	}

	conn, err := net.ListenPacket("udp4", ":"+strconv.Itoa(port))
	if err != nil {
		return nil, fmt.Errorf("p2p: listen udp %d: %w", port, err)
	}
	n.listenAddr = conn.LocalAddr().String()
	n.conn = conn

	starting := cfg.Bootstrap
	if starting == nil {
		starting = func() ([]dht.Addr, error) { return dht.GlobalBootstrapAddrs("udp4") }
	}
	n.starting = starting
	n.peerStore = &dhtPeerStore{c: n.peers, priv: n.known.Private}
	dhtCfg := dht.ServerConfig{
		Conn:          conn,
		StartingNodes: starting,
		OnQuery:       n.onQuery,
		OnAnnouncePeer: func(ih metainfo.Hash, ip net.IP, port int, portOK bool) {
			n.inbound.Add(1)
			n.inboundLast.Store(time.Now().UnixNano())
			n.inboundHash.Add(1)
			if portOK && port > 0 && port <= 65535 {
				if ip4 := ip.To4(); ip4 != nil {
					var h [20]byte
					copy(h[:], ih[:])
					n.peers.Add(h, netip.AddrPortFrom(netip.AddrFrom4([4]byte(ip4)), uint16(port)))
				}
			}
		},
		PeerStore: n.peerStore,
	}
	if ext.IsValid() && ext.Addr().Unmap().Is4() {
		dhtCfg.PublicIP = net.IP(ext.Addr().AsSlice())
	}
	srv, err := dht.NewServer(&dhtCfg)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("p2p: dht server: %w", err)
	}
	n.srv = srv
	logf("p2p: dht node %s on %s, external %s", n.NodeIDHex()[:8], n.listenAddr, n.ExternalAddrString())

	n.client, err = newTorrentClient(filepath.Join(stateDir, "bundles"))
	if err != nil {
		srv.Close()
		conn.Close()
		return nil, fmt.Errorf("p2p: torrent client: %w", err)
	}
	n.spider = newSpider(n)
	n.fed = newFederation(n)
	return n, nil
}

// loadKnown reads the whole index into the RAM set the DHT hook checks.
func (n *Node) loadKnown() error {
	start := time.Now()
	var count int
	err := n.cfg.Store.InfoHashes(func(hash [20]byte, private bool) error {
		n.known.Add(hash, private)
		count++
		return nil
	})
	if err != nil {
		return err
	}
	n.logf("p2p: %d info-hashes loaded in RAM in %s", count, time.Since(start).Round(time.Millisecond))
	return nil
}

// newTorrentClient builds the one client the spider and the federation share.
// Its own DHT and trackers are off: peer discovery is the job of our DHT
// server, so a second UDP port and a second routing table would only be noise.
func newTorrentClient(bundlesDir string) (*torrent.Client, error) {
	tcfg := torrent.NewDefaultClientConfig()
	tcfg.DataDir = bundlesDir
	tcfg.NoDHT = true
	tcfg.DisableTrackers = true
	tcfg.NoDefaultPortForwarding = true
	tcfg.Seed = true
	tcfg.ListenPort = 0
	return torrent.NewClient(tcfg)
}

// onQuery is the DHT hook: every query another node sends is proof that our
// UDP port is reachable from the internet, and every hash it mentions is a
// candidate for the spider.
func (n *Node) onQuery(query *krpc.Msg, source net.Addr) bool {
	n.inbound.Add(1)
	n.inboundLast.Store(time.Now().UnixNano())
	if query == nil || query.A == nil {
		return true
	}
	switch query.Q {
	case "get_peers", "announce_peer":
		n.inboundHash.Add(1)
		var h [20]byte
		copy(h[:], query.A.InfoHash[:])
		if h != ([20]byte{}) {
			// A client asking who serves this hash is itself part of the swarm:
			// remembering it costs nothing and helps the next client.
			if query.Q == "get_peers" {
				if ap, ok := addrPortFromNet(source); ok {
					n.peers.Add(h, ap)
				}
			}
			n.spider.offer(h)
		}
	}
	return true
}

// streamPeers runs a get_peers traversal for hash and feeds every peer it hears
// about into t and into our peer cache, until the returned stop function is
// called. It is the one place where a torrent gets peers: the client's own DHT
// is off, our DHT server is the only port this node opens.
func (n *Node) streamPeers(ctx context.Context, t *torrent.Torrent, hash [20]byte) func() {
	ann, err := n.srv.AnnounceTraversal(hash)
	if err != nil {
		return func() {}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				ann.Close()
				return
			case pv, ok := <-ann.Peers:
				if !ok {
					return
				}
				var peers []torrent.PeerInfo
				for _, p := range pv.Peers {
					ap, ok := krpcPeerAddrPort(p)
					if !ok {
						continue
					}
					n.peers.Add(hash, ap)
					peers = append(peers, torrent.PeerInfo{Addr: ap, Source: torrent.PeerSourceDhtGetPeers})
				}
				if len(peers) > 0 {
					t.AddPeers(peers)
				}
			}
		}
	}()
	return func() {
		ann.Close()
		<-done
	}
}

// krpcPeerAddrPort converts a DHT node address to netip.
func krpcPeerAddrPort(p krpc.NodeAddr) (netip.AddrPort, bool) {
	ip4 := p.IP.To4()
	if ip4 == nil || p.Port <= 0 || p.Port > 65535 {
		return netip.AddrPort{}, false
	}
	return netip.AddrPortFrom(netip.AddrFrom4([4]byte(ip4)), uint16(p.Port)), true
}

func addrPortFromNet(a net.Addr) (netip.AddrPort, bool) {
	ua, ok := a.(*net.UDPAddr)
	if !ok || ua == nil {
		return netip.AddrPort{}, false
	}
	ap := ua.AddrPort()
	return netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port()), ap.IsValid()
}

// Run drives the long-lived loops until ctx is cancelled. It waits for every
// subsystem to return before leaving, so the caller can close the node (and
// its sockets/client) without racing an in-flight goroutine.
func (n *Node) Run(ctx context.Context) {
	n.restoreRouting()
	n.bootstrap(ctx)
	var wg sync.WaitGroup
	run := func(fn func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fn()
		}()
	}
	run(func() { n.routingLoop(ctx) })
	run(func() { n.spider.Run(ctx) })
	run(func() { n.fed.Run(ctx) })
	<-ctx.Done()
	wg.Wait()
}

// bootstrap brings the routing table up: the saved one first, then the public
// routers, so a restart resumes where it left off instead of starting cold.
func (n *Node) bootstrap(ctx context.Context) {
	bctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	// The library's traversal seeds itself from the routing table and falls
	// back to the configured starting nodes only when the table is empty —
	// and its nodes never expire. A table restored from disk full of dead
	// addresses therefore walls the node off: the traversal pings the dead
	// ones, stalls, reports "context deadline exceeded", and the routers are
	// never asked. Ping them here first, in parallel, so the traversal has
	// live nodes to start from.
	if err := n.bootstrapWith(bctx); err != nil {
		n.logf("p2p: bootstrap: %v", err)
		return
	}
	n.logf("p2p: bootstrap done, %d nodes in the table", len(n.srv.Nodes()))
	n.learnObservedAddr(ctx)
}

// bootstrapWith pings the public routers and then lets the library's traversal
// walk the table. Both the startup bootstrap and the periodic re-bootstrap go
// through here: the dead-table trap described above is not a startup-only one.
func (n *Node) bootstrapWith(ctx context.Context) error {
	if live := n.pingRouters(ctx); live > 0 {
		n.logf("p2p: %d public router(s) answered", live)
	}
	_, err := n.srv.BootstrapContext(ctx)
	return err
}

// pingRouters sends a find_node to every configured starting node and waits
// for the answers: a reply is what puts the router into the routing table, so
// the traversal that follows sees it.
func (n *Node) pingRouters(ctx context.Context) int {
	if n.starting == nil {
		return 0
	}
	addrs, err := n.starting()
	if err != nil {
		n.logf("p2p: resolve routers: %v", err)
		return 0
	}
	var wg sync.WaitGroup
	var live atomic.Int64
	for _, a := range addrs {
		ua, ok := a.Raw().(*net.UDPAddr)
		if !ok || ua == nil {
			continue
		}
		wg.Add(1)
		go func(ua *net.UDPAddr) {
			defer wg.Done()
			if res := n.srv.Ping(ua); res.Err == nil {
				live.Add(1)
			}
		}(ua)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
	}
	return int(live.Load())
}

// learnObservedAddr asks nodes that already hold us in their routing table how
// they see us: a find_node for our own id comes back with the closest nodes,
// and that list normally contains ourselves at the address they will dial.
// It is what fills in the external address shown on the settings page and what
// tells the operator whether the port forward works.
func (n *Node) learnObservedAddr(ctx context.Context) (netip.AddrPort, bool) {
	self := metainfo.Hash(n.srv.ID())
	var best netip.AddrPort
	for _, ni := range n.srv.Nodes() {
		if ctx.Err() != nil {
			break
		}
		qctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		res := n.srv.Query(qctx, dht.NewAddr(&net.UDPAddr{IP: ni.Addr.IP, Port: ni.Addr.Port}), "find_node",
			dht.QueryInput{MsgArgs: krpc.MsgArgs{Target: krpc.ID(self)}})
		cancel()
		if res.ToError() != nil || res.Reply.R == nil {
			continue
		}
		for _, cand := range res.Reply.R.Nodes {
			if krpc.ID(cand.ID) != krpc.ID(self) {
				continue
			}
			ip4 := cand.Addr.IP.To4()
			if ip4 == nil || cand.Addr.Port <= 0 || cand.Addr.Port > 65535 {
				continue
			}
			best = netip.AddrPortFrom(netip.AddrFrom4([4]byte(ip4)), uint16(cand.Addr.Port))
			break
		}
		if best.IsValid() {
			break
		}
	}
	if best.IsValid() {
		n.extAddr.Store(&best)
		n.logf("p2p: DHT nodes see this node at %s", best)
		return best, true
	}
	return netip.AddrPort{}, false
}

// routingLoop keeps the DHT connected and persists the routing table, so a
// restart does not spend the first minutes re-discovering the network.
func (n *Node) routingLoop(ctx context.Context) {
	save := time.NewTicker(5 * time.Minute)
	refresh := time.NewTicker(20 * time.Minute)
	warm := time.NewTicker(2 * time.Minute)
	defer save.Stop()
	defer refresh.Stop()
	defer warm.Stop()
	for {
		select {
		case <-ctx.Done():
			n.saveRouting()
			return
		case <-save.C:
			n.saveRouting()
		case <-refresh.C:
			rctx, cancel := context.WithTimeout(ctx, 45*time.Second)
			if err := n.bootstrapWith(rctx); err != nil {
				n.logf("p2p: re-bootstrap: %v", err)
			}
			cancel()
		case <-warm.C:
			n.warmPeers(ctx)
		}
	}
}

// warmPeers announces the freshest public hashes in the DHT so the peer cache
// holds real addresses for what users search for. This is the "parser check"
// path from the design: the trackers gave us the hash, the DHT gives us the
// swarm, and a get_peers from a client can then be answered usefully even when
// every tracker is blocked for that client.
func (n *Node) warmPeers(ctx context.Context) {
	hashes, err := n.cfg.Store.FreshInfoHashes(20)
	if err != nil {
		n.logf("p2p: warm peers: %v", err)
		return
	}
	for _, h := range hashes {
		if ctx.Err() != nil {
			return
		}
		n.lookupPeers(ctx, h, 6*time.Second)
	}
}

// lookupPeers runs a get_peers traversal and keeps every peer it hears about.
func (n *Node) lookupPeers(ctx context.Context, hash [20]byte, budget time.Duration) int {
	lctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	ann, err := n.srv.AnnounceTraversal(hash)
	if err != nil {
		return 0
	}
	defer ann.Close()
	found := 0
	for {
		select {
		case <-lctx.Done():
			return found
		case pv, ok := <-ann.Peers:
			if !ok {
				return found
			}
			for _, p := range pv.Peers {
				if ap, ok := krpcPeerAddrPort(p); ok && n.peers.Add(hash, ap) {
					found++
				}
			}
		}
	}
}

// routingPath is where the DHT routing table lives between restarts.
func routingTablePath(settings app.P2PSettings, stateDir string) string {
	if v := strings.TrimSpace(settings.RoutingFile); v != "" {
		return v
	}
	return filepath.Join(stateDir, "dht_routing.gob")
}

func (n *Node) routingPath() string { return n.routing.path }

func (n *Node) saveRouting() {
	nodes := n.srv.Nodes()
	if len(nodes) == 0 {
		return
	}
	if err := n.routing.save(nodes); err != nil {
		n.logf("p2p: save routing: %v", err)
	}
}

// routingFile is the persisted DHT routing table. The periodic saver and the
// shutdown both write it, and they share one temp name, so the writes are
// serialized here: without that the second rename lost the file the first had
// just written, and every stop of the node logged "no such file or directory".
//
// The replacement itself is atomic: a reader never sees a half-written table
// and a crash mid-write leaves the old one in place.
type routingFile struct {
	mu   sync.Mutex
	path string
}

func (f *routingFile) save(nodes []krpc.NodeInfo) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	tmp := f.path + ".tmp"
	if err := dht.WriteNodesToFile(nodes, tmp); err != nil {
		return err
	}
	return os.Rename(tmp, f.path)
}

func (n *Node) restoreRouting() {
	path := n.routingPath()
	nodes, err := dht.ReadNodesFromFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			n.logf("p2p: read routing: %v", err)
		}
		return
	}
	added := 0
	for _, ni := range nodes {
		if err := n.srv.AddNode(ni); err == nil {
			added++
		}
	}
	n.logf("p2p: %d/%d saved DHT nodes restored", added, len(nodes))
}

// Close stops everything and persists the routing table.
func (n *Node) Close() error {
	if n == nil {
		return nil
	}
	if n.srv != nil {
		n.saveRouting()
		n.srv.Close()
	}
	if n.client != nil {
		n.client.Close()
	}
	if n.conn != nil {
		_ = n.conn.Close()
	}
	return nil
}

func (n *Node) configuredExternalAddr() netip.AddrPort {
	raw := strings.TrimSpace(n.cfg.Settings.ExternalAddr)
	if raw == "" {
		return netip.AddrPort{}
	}
	if ap, err := netip.ParseAddrPort(raw); err == nil {
		return ap
	}
	if ip, err := netip.ParseAddr(raw); err == nil {
		return netip.AddrPortFrom(ip, uint16(n.cfg.Settings.ListenPortOr()))
	}
	return netip.AddrPort{}
}

// ExternalAddr is what goes into &x.pe= of the magnets handed to clients.
func (n *Node) ExternalAddr() netip.AddrPort {
	if p := n.extAddr.Load(); p != nil {
		return *p
	}
	return netip.AddrPort{}
}

func (n *Node) ExternalAddrString() string {
	if a := n.ExternalAddr(); a.IsValid() {
		return a.String()
	}
	return ""
}

// NodeIDHex is the DHT node id as hex.
func (n *Node) NodeIDHex() string {
	if n.srv == nil {
		return ""
	}
	id := n.srv.ID()
	return hex.EncodeToString(id[:])
}

// Key exposes the node's federation identity.
func (n *Node) Key() *NodeKey { return n.key }

// Spider and Federation expose the subsystems to the admin endpoints.
func (n *Node) Spider() *Spider         { return n.spider }
func (n *Node) Federation() *Federation { return n.fed }

// Store is the persistence the engine reads known hashes from.
func (n *Node) Store() Store { return n.cfg.Store }

// Known reports whether the index already holds hash.
func (n *Node) Known(hash [20]byte) bool { return n.known.Has(hash) }

// Status is the snapshot /admin/p2p/status renders.
type Status struct {
	ListenAddr     string          `json:"listen_addr"`
	ExternalAddr   string          `json:"external_addr"`
	PublicKey      string          `json:"public_key"`
	NodeID         string          `json:"node_id"`
	RoutingNodes   int             `json:"routing_nodes"`
	GoodNodes      int             `json:"good_nodes"`
	KnownHashes    int             `json:"known_hashes"`
	CachedPeers    int             `json:"cached_peers"`
	CachedHashes   int             `json:"cached_hashes"`
	InboundQueries int64           `json:"inbound_queries"`
	InboundHashes  int64           `json:"inbound_hash_queries"`
	InboundLast    string          `json:"inbound_last"`
	GetPeersAsked  int64           `json:"get_peers_asked"`
	GetPeersDenied int64           `json:"get_peers_private_denied"`
	Uptime         string          `json:"uptime"`
	Spider         SpiderStats     `json:"spider"`
	Federation     FederationStats `json:"federation"`
}

func (n *Node) Status() Status {
	st := Status{
		ListenAddr:     n.listenAddr,
		ExternalAddr:   n.ExternalAddrString(),
		PublicKey:      n.key.PublicHex(),
		NodeID:         n.NodeIDHex(),
		KnownHashes:    n.known.Len(),
		CachedPeers:    n.peers.Len(),
		CachedHashes:   n.peers.Hashes(),
		InboundQueries: n.inbound.Load(),
		InboundHashes:  n.inboundHash.Load(),
		Uptime:         time.Since(n.started).Round(time.Second).String(),
	}
	if n.srv != nil {
		s := n.srv.Stats()
		st.RoutingNodes = s.Nodes
		st.GoodNodes = s.GoodNodes
	}
	if last := n.inboundLast.Load(); last > 0 {
		st.InboundLast = time.Unix(0, last).Format(time.RFC3339)
	}
	if n.peerStore != nil {
		st.GetPeersAsked = n.peerStore.asked.Load()
		st.GetPeersDenied = n.peerStore.denied.Load()
	}
	if n.spider != nil {
		st.Spider = n.spider.Stats()
	}
	if n.fed != nil {
		st.Federation = n.fed.Stats()
	}
	return st
}

// The peer cache satisfies the DHT server's peer store contract.
var _ peer_store.Interface = (*dhtPeerStore)(nil)
