package p2p

import (
	"net/netip"
	"testing"
	"time"
)

func addrPort(t *testing.T, s string) netip.AddrPort {
	t.Helper()
	ap, err := netip.ParseAddrPort(s)
	if err != nil {
		t.Fatalf("bad test address %q: %v", s, err)
	}
	return ap
}

func TestPeerCacheAddGet(t *testing.T) {
	c := newPeerCache(100, time.Hour)
	h := hashOf(1)
	a := addrPort(t, "203.0.113.5:6881")
	if !c.Add(h, a) {
		t.Fatal("Add refused a public address")
	}
	got := c.Get(h)
	if len(got) != 1 || got[0] != a {
		t.Fatalf("Get = %v, want [%v]", got, a)
	}
	if c.Len() != 1 || c.Hashes() != 1 {
		t.Fatalf("Len/Hashes = %d/%d, want 1/1", c.Len(), c.Hashes())
	}
	if !c.Has(h) {
		t.Fatal("Has = false after Add")
	}
}

func TestPeerCacheDedupes(t *testing.T) {
	c := newPeerCache(100, time.Hour)
	h := hashOf(2)
	a := addrPort(t, "203.0.113.5:6881")
	c.Add(h, a)
	c.Add(h, a)
	if got := c.Get(h); len(got) != 1 {
		t.Fatalf("duplicate address stored: %v", got)
	}
	if c.Len() != 1 {
		t.Fatalf("Len = %d, want 1", c.Len())
	}
}

// Private, loopback and unspecified addresses are what a DHT returns when a
// node announces from behind NAT without a forward. Handing them to a client
// wastes its connect attempts and flushes real peers out of the budget.
func TestPeerCacheRefusesUnusableAddresses(t *testing.T) {
	c := newPeerCache(100, time.Hour)
	h := hashOf(3)
	for _, s := range []string{"127.0.0.1:6881", "192.168.1.10:6881", "10.0.0.5:6881", "0.0.0.0:6881", "203.0.113.5:0"} {
		if c.Add(h, addrPort(t, s)) {
			t.Errorf("Add accepted %s", s)
		}
	}
	if c.Len() != 0 || c.Has(h) {
		t.Fatalf("cache is not empty after refused adds: Len=%d", c.Len())
	}
}

func TestPeerCacheExpiry(t *testing.T) {
	c := newPeerCache(100, time.Minute)
	now := time.Unix(1700000000, 0)
	c.now = func() time.Time { return now }
	h := hashOf(4)
	c.Add(h, addrPort(t, "203.0.113.5:6881"))

	if len(c.Get(h)) != 1 {
		t.Fatal("peer expired too early")
	}
	now = now.Add(2 * time.Minute)
	if got := c.Get(h); len(got) != 0 {
		t.Fatalf("expired peer returned: %v", got)
	}
	if c.Hashes() != 0 {
		t.Fatalf("expired hash kept in cache: Hashes=%d", c.Hashes())
	}
	if c.Len() != 0 {
		t.Fatalf("Len = %d after expiry, want 0", c.Len())
	}
}

func TestPeerCachePerHashLimit(t *testing.T) {
	c := newPeerCache(1000, time.Hour)
	h := hashOf(5)
	for i := 0; i < peersPerHash+10; i++ {
		ap := netip.AddrPortFrom(netip.AddrFrom4([4]byte{203, 0, 113, byte(i + 1)}), 6881)
		c.Add(h, ap)
	}
	if got := c.Get(h); len(got) != peersPerHash {
		t.Fatalf("per-hash peers = %d, want %d", len(got), peersPerHash)
	}
	if c.Len() != peersPerHash {
		t.Fatalf("Len = %d, want %d", c.Len(), peersPerHash)
	}
}

// Capacity is enforced per info-hash from the cold end of the LRU: the whole
// hash goes, its addresses are never orphaned in `size`.
func TestPeerCacheGlobalCapacity(t *testing.T) {
	c := newPeerCache(4, time.Hour)
	for i := 0; i < 10; i++ {
		h := hashOf(byte(i + 1))
		c.Add(h, addrPort(t, "203.0.113.5:6881"))
	}
	if c.Len() > 4 {
		t.Fatalf("Len = %d, capacity 4 exceeded", c.Len())
	}
	if !c.Has(hashOf(10)) {
		t.Fatal("the newest hash was evicted")
	}
	if c.Has(hashOf(1)) {
		t.Fatal("the oldest hash survived the trim")
	}
	if c.Len() != c.Hashes() {
		t.Fatalf("size accounting drifted: Len=%d Hashes=%d", c.Len(), c.Hashes())
	}
}
