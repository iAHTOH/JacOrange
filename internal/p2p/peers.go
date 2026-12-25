package p2p

import (
	"container/list"
	"math/rand"
	"net/netip"
	"sync"
	"time"
)

// How many addresses are kept per info-hash. BEP 5 lets a node answer a
// get_peers with a compact list of peers; libtorrent-family clients send 50
// and most clients accept at least 20, so 50 is what a well-behaved node
// returns and therefore what is worth remembering.
const peersPerHash = 50

// peerCache is the btih → []AddrPort map behind two things:
//
//   - answering a client's get_peers with peers it can actually connect to,
//     which is how jacorange helps a Lampa/TorrServer user whose trackers are
//     blocked;
//   - telling the metadata spider where to look for a new info-hash.
//
// It is deliberately in memory and lossy: DHT traffic is thousands of events
// per minute, and a peer nobody announced for two hours is stale anyway. The
// database is never consulted on this path.
type peerCache struct {
	mu   sync.Mutex
	max  int
	ttl  time.Duration
	now  func() time.Time
	m    map[[20]byte]*hashPeers
	lru  *list.List // of *hashPeers, most recently used in front
	size int        // total addresses across all hashes
}

type peerEntry struct {
	addr   netip.AddrPort
	expiry time.Time
}

type hashPeers struct {
	hash  [20]byte
	peers []peerEntry
	elem  *list.Element
}

func newPeerCache(max int, ttl time.Duration) *peerCache {
	if max <= 0 {
		max = 500000
	}
	if ttl <= 0 {
		ttl = 2 * time.Hour
	}
	return &peerCache{
		max: max,
		ttl: ttl,
		now: time.Now,
		m:   make(map[[20]byte]*hashPeers),
		lru: list.New(),
	}
}

// Add remembers that addr serves or wants hash. Private and loopback addresses
// are refused: they would be handed to clients that cannot use them and would
// flush real peers out of the per-hash budget.
func (c *peerCache) Add(hash [20]byte, addr netip.AddrPort) bool {
	addr = netip.AddrPortFrom(addr.Addr().Unmap(), addr.Port())
	if !addr.IsValid() || addr.Port() == 0 || !usablePeerAddr(addr.Addr()) {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	hp := c.m[hash]
	if hp == nil {
		hp = &hashPeers{hash: hash}
		hp.elem = c.lru.PushFront(hp)
		c.m[hash] = hp
	} else {
		c.lru.MoveToFront(hp.elem)
	}
	for i := range hp.peers {
		if hp.peers[i].addr == addr {
			hp.peers[i].expiry = now.Add(c.ttl)
			return true
		}
	}
	if len(hp.peers) >= peersPerHash {
		// Drop the stalest entry rather than refusing the newcomer: the whole
		// point is that fresh announce_peer data is what clients need.
		worst := 0
		for i := range hp.peers {
			if hp.peers[i].expiry.Before(hp.peers[worst].expiry) {
				worst = i
			}
		}
		hp.peers[worst] = peerEntry{addr: addr, expiry: now.Add(c.ttl)}
		return true
	}
	hp.peers = append(hp.peers, peerEntry{addr: addr, expiry: now.Add(c.ttl)})
	c.size++
	c.trimLocked()
	return true
}

// Get returns up to peersPerHash live addresses for hash, in random order: a
// client asking twice must not be told to hammer the same first peer.
func (c *peerCache) Get(hash [20]byte) []netip.AddrPort {
	c.mu.Lock()
	defer c.mu.Unlock()
	hp := c.m[hash]
	if hp == nil {
		return nil
	}
	now := c.now()
	live := hp.peers[:0]
	expired := 0
	for _, p := range hp.peers {
		if p.expiry.After(now) {
			live = append(live, p)
		} else {
			expired++
		}
	}
	hp.peers = live
	// The accounting has to follow the eviction, or `size` slowly drifts above
	// the real number of addresses and the cache trims live peers early.
	c.size -= expired
	if c.size < 0 {
		c.size = 0
	}
	if len(hp.peers) == 0 {
		c.dropLocked(hp)
		return nil
	}
	c.lru.MoveToFront(hp.elem)
	out := make([]netip.AddrPort, len(hp.peers))
	for i, p := range hp.peers {
		out[i] = p.addr
	}
	rand.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	return out
}

// Has reports whether the cache knows any peer for hash. It is what the spider
// uses to decide a torrent is worth resolving: a hash nobody has a peer for
// cannot be downloaded, and the DHT traffic that named it is all there is.
func (c *peerCache) Has(hash [20]byte) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	hp := c.m[hash]
	if hp == nil {
		return false
	}
	now := c.now()
	for _, p := range hp.peers {
		if p.expiry.After(now) {
			return true
		}
	}
	return false
}

// Len is the number of cached addresses, Hashes the number of info-hashes.
func (c *peerCache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.size
}

func (c *peerCache) Hashes() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.m)
}

// trimLocked enforces the global capacity by forgetting whole info-hashes from
// the cold end of the LRU list.
func (c *peerCache) trimLocked() {
	for c.size > c.max {
		back := c.lru.Back()
		if back == nil {
			return
		}
		hp, _ := back.Value.(*hashPeers)
		if hp == nil {
			c.lru.Remove(back)
			continue
		}
		c.dropLocked(hp)
	}
}

func (c *peerCache) dropLocked(hp *hashPeers) {
	c.size -= len(hp.peers)
	if c.size < 0 {
		c.size = 0
	}
	if hp.elem != nil {
		c.lru.Remove(hp.elem)
		hp.elem = nil
	}
	delete(c.m, hp.hash)
}

// usablePeerAddr keeps only addresses a remote client could conceivably dial.
func usablePeerAddr(a netip.Addr) bool {
	if !a.IsValid() || a.IsUnspecified() || a.IsLoopback() || a.IsMulticast() {
		return false
	}
	return a.IsGlobalUnicast() && !a.IsPrivate()
}
