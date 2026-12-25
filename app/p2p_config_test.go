package app

import (
	"strings"
	"testing"
	"time"
)

func TestP2PKeysRoundTrip(t *testing.T) {
	src := `
p2p:
  enable: true
  listen_port: 6882
  external_addr: "203.0.113.9:6882"
  max_peers_cache: 123456
  state_dir: "Data/p2p-test"
  spider:
    enable: true
    workers: 50
    queue_size: 2048
    max_concurrent: 12
    metadata_timeout: "20s"
  federation:
    enable: true
    bootstrap_peers: ["aa11", "bb22"]
    publish_interval: "7m"
    subscribe_interval: "2m"
    items_per_bundle: 42
    bundle_ttl: "6h"
`
	var cfg Config
	parseYAMLIntoConfig(src, &cfg)
	p := cfg.P2P
	if !p.Enable || p.ListenPort != 6882 || p.ExternalAddr != "203.0.113.9:6882" {
		t.Fatalf("core keys: %+v", p)
	}
	if p.MaxPeersCache != 123456 || p.StateDir != "Data/p2p-test" {
		t.Fatalf("cache/state: %+v", p)
	}
	if p.Spider.WorkersOr() != 50 || p.Spider.QueueLen() != 2048 || p.Spider.Concurrent() != 12 {
		t.Fatalf("spider: %+v", p.Spider)
	}
	if p.Spider.MetaTimeout() != 20*time.Second {
		t.Fatalf("MetadataTimeout = %s, want 20s", p.Spider.MetaTimeout())
	}
	if !p.Federation.Enable || p.Federation.BundleItems() != 42 {
		t.Fatalf("federation: %+v", p.Federation)
	}
	if p.Federation.PublishEvery() != 7*time.Minute || p.Federation.SubscribeEvery() != 2*time.Minute {
		t.Fatalf("intervals: publish %s subscribe %s", p.Federation.PublishEvery(), p.Federation.SubscribeEvery())
	}
	if p.Federation.BundleLifetime() != 6*time.Hour {
		t.Fatalf("bundle ttl = %s", p.Federation.BundleLifetime())
	}
	if len(p.Federation.BootstrapPeers) != 2 || p.Federation.BootstrapPeers[0] != "aa11" {
		t.Fatalf("bootstrap_peers = %v", p.Federation.BootstrapPeers)
	}

	// A save must write every key back, or the next restart silently drops them.
	out := MarshalYAML(cfg)
	for _, key := range []string{
		"p2p:", "enable: true", "listen_port: 6882", "state_dir: Data/p2p-test",
		"spider:", "max_concurrent: 12", "metadata_timeout: 20s",
		"federation:", "publish_interval: 7m", "subscribe_interval: 2m",
		"items_per_bundle: 42", "bundle_ttl: 6h", "aa11",
	} {
		if !strings.Contains(out, key) {
			t.Errorf("MarshalYAML lost %q; got:\n%s", key, out)
		}
	}
	var back Config
	parseYAMLIntoConfig(out, &back)
	if !back.P2P.Enable || back.P2P.ListenPort != 6882 || back.P2P.Federation.PublishEvery() != 7*time.Minute {
		t.Errorf("round trip lost settings: %+v", back.P2P)
	}
}

// An init.yaml written from the first draft of the p2p spec spells several
// keys differently (bare minutes/seconds, publish_enable). Those files must
// keep meaning what their author wrote.
func TestP2PLegacySpellingsStillParse(t *testing.T) {
	src := `
p2p:
  enable: true
  listen_port: 6881
  spider:
    enable: true
    max_concurrent_meta: 25
    meta_timeout_sec: 12
  federation:
    publish_enable: true
    publish_interval_min: 15
    min_batch_items: 10
    subscribe_interval_min: 5
`
	var cfg Config
	parseYAMLIntoConfig(src, &cfg)
	if cfg.P2P.Spider.Concurrent() != 25 {
		t.Errorf("max_concurrent_meta = %d, want 25", cfg.P2P.Spider.Concurrent())
	}
	if cfg.P2P.Spider.MetaTimeout() != 12*time.Second {
		t.Errorf("meta_timeout_sec → %s, want 12s", cfg.P2P.Spider.MetaTimeout())
	}
	if !cfg.P2P.Federation.Enable {
		t.Error("publish_enable was not read")
	}
	if cfg.P2P.Federation.PublishEvery() != 15*time.Minute {
		t.Errorf("publish_interval_min → %s, want 15m", cfg.P2P.Federation.PublishEvery())
	}
	if cfg.P2P.Federation.BundleItems() != 10 {
		t.Errorf("min_batch_items = %d, want 10", cfg.P2P.Federation.BundleItems())
	}
	if cfg.P2P.Federation.SubscribeEvery() != 5*time.Minute {
		t.Errorf("subscribe_interval_min → %s, want 5m", cfg.P2P.Federation.SubscribeEvery())
	}
}

// Absent keys must leave the engine off, and every effective value must come
// from the documented default rather than from a zero value that would mean
// "no listener", "publish never" or "instant expiry".
func TestP2PDefaults(t *testing.T) {
	var cfg Config
	parseYAMLIntoConfig("listenport: 9117\n", &cfg)
	if cfg.P2P.Enable {
		t.Fatal("p2p defaulted to on")
	}
	s := cfg.P2P
	if s.StateDirPath() != DefaultP2PStateDir {
		t.Errorf("StateDirPath = %q", s.StateDirPath())
	}
	if s.ListenPortOr() != DefaultP2PListenPort {
		t.Errorf("ListenPortOr = %d", s.ListenPortOr())
	}
	if s.CacheSize() != DefaultPeersCache {
		t.Errorf("CacheSize = %d", s.CacheSize())
	}
	if s.Spider.WorkersOr() != DefaultP2PSpiderWorkers || s.Spider.QueueLen() != DefaultP2PSpiderQueue {
		t.Errorf("spider workers/queue = %d/%d", s.Spider.WorkersOr(), s.Spider.QueueLen())
	}
	// A semaphore wider than the worker pool never blocks; it must follow it.
	if s.Spider.Concurrent() != s.Spider.WorkersOr() {
		t.Errorf("Concurrent = %d, want the worker count %d", s.Spider.Concurrent(), s.Spider.WorkersOr())
	}
	if s.Spider.MetaTimeout() != DefaultP2PMetaTimeout {
		t.Errorf("MetaTimeout = %s", s.Spider.MetaTimeout())
	}
	if s.Federation.PublishEvery() != DefaultPublishInterval || s.Federation.SubscribeEvery() != DefaultSubscribeEvery {
		t.Errorf("intervals = %s / %s", s.Federation.PublishEvery(), s.Federation.SubscribeEvery())
	}
	if s.Federation.BundleItems() != DefaultItemsPerBundle || s.Federation.BundleLifetime() != DefaultBundleTTL {
		t.Errorf("bundle items/ttl = %d / %s", s.Federation.BundleItems(), s.Federation.BundleLifetime())
	}
}

// A bare number is seconds: the shape an operator types without thinking.
func TestP2PDurationBareNumberIsSeconds(t *testing.T) {
	var cfg Config
	parseYAMLIntoConfig("p2p:\n  spider:\n    metadata_timeout: 45\n  federation:\n    publish_interval: 600\n", &cfg)
	if cfg.P2P.Spider.MetaTimeout() != 45*time.Second {
		t.Errorf("metadata_timeout: 45 → %s, want 45s", cfg.P2P.Spider.MetaTimeout())
	}
	if cfg.P2P.Federation.PublishEvery() != 10*time.Minute {
		t.Errorf("publish_interval: 600 → %s, want 10m", cfg.P2P.Federation.PublishEvery())
	}
	if got := parseDurationOr("garbage", time.Minute); got != time.Minute {
		t.Errorf("parseDurationOr(garbage) = %s, want the default", got)
	}
}

// A settings block written two different ways but meaning the same thing must
// compare equal: the reloader rebuilds the P2P node only on a real change, and
// init.yaml gets rewritten with defaults spelled out all the time.
func TestP2PEffectiveSame(t *testing.T) {
	a := P2PSettings{
		Enable: true,
		Spider: P2PSpiderSettings{Workers: 0, QueueSize: 0, MetadataTimeout: ""},
		Federation: P2PFederationSettings{
			Enable:         true,
			BootstrapPeers: []string{"BB22", " aa11 ", "aa11"},
			BundleTTL:      "24h",
		},
	}
	b := P2PSettings{
		Enable:        true,
		ListenPort:    DefaultP2PListenPort,
		MaxPeersCache: DefaultPeersCache,
		StateDir:      DefaultP2PStateDir,
		Spider: P2PSpiderSettings{
			Workers:         DefaultP2PSpiderWorkers,
			QueueSize:       DefaultP2PSpiderQueue,
			MaxConcurrent:   DefaultP2PSpiderWorkers,
			MetadataTimeout: "30s",
		},
		Federation: P2PFederationSettings{
			Enable:            true,
			BootstrapPeers:    []string{"aa11", "bb22"},
			PublishInterval:   DefaultPublishInterval.String(),
			SubscribeInterval: DefaultSubscribeEvery.String(),
			ItemsPerBundle:    DefaultItemsPerBundle,
			BundleTTL:         DefaultBundleTTL.String(),
		},
	}
	if !a.Effective().Same(b.Effective()) {
		t.Fatalf("effective settings differ:\n a=%+v\n b=%+v", a.Effective(), b.Effective())
	}
	if a.Effective().Same(a.Effective()) != true {
		t.Fatal("Effective is not idempotent")
	}

	// A real change must be seen.
	c := b
	c.Spider.Workers = 3
	if a.Effective().Same(c.Effective()) {
		t.Error("worker count change went unnoticed")
	}
	d := b
	d.ListenPort = 6882
	if a.Effective().Same(d.Effective()) {
		t.Error("listen_port change went unnoticed")
	}
	e := b
	e.Federation.BootstrapPeers = []string{"aa11"}
	if a.Effective().Same(e.Effective()) {
		t.Error("bootstrap peer list change went unnoticed")
	}
	f := b
	f.Enable = false
	if a.Effective().Same(f.Effective()) {
		t.Error("enable flag change went unnoticed")
	}
}
