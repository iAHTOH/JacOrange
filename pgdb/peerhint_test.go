package pgdb

import (
	"testing"

	"jacorange/app"
)

// The x.pe= address in served magnets must be the live node's view, not the
// address written in init.yaml at boot: the DHT learns the real one, and a
// stale value would make every magnet unconnectable.
func TestPeerPointsPrefersLiveHint(t *testing.T) {
	cfg := app.Config{}
	cfg.P2P.ExternalAddr = "198.51.100.1:6881"
	db := &DB{cfg: cfg}

	if got := db.peerPoints(); len(got) != 1 || got[0] != "198.51.100.1:6881" {
		t.Fatalf("without a node: %v, want the configured address", got)
	}

	db.SetPeerHint(func() string { return "203.0.113.9:6881" })
	if got := db.peerPoints(); len(got) != 1 || got[0] != "203.0.113.9:6881" {
		t.Fatalf("with a live node: %v, want the live address", got)
	}

	// A node that has not learned its address yet must not produce a bogus
	// x.pe= entry — the configured address is the fallback.
	db.SetPeerHint(func() string { return "" })
	if got := db.peerPoints(); len(got) != 1 || got[0] != "198.51.100.1:6881" {
		t.Fatalf("with an addressless node: %v, want the configured address", got)
	}

	// No node and no config: no hint at all, the magnet is built without it.
	db2 := &DB{cfg: app.Config{}}
	if got := db2.peerPoints(); len(got) != 0 {
		t.Fatalf("with nothing configured: %v, want no peer hint", got)
	}
}
