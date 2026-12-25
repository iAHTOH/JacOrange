package main

import (
	"testing"

	"jacorange/app"
)

func p2pTestConfig(enable bool, mutate func(*app.P2PSettings)) app.Config {
	var cfg app.Config
	cfg.P2P.Enable = enable
	if mutate != nil {
		mutate(&cfg.P2P)
	}
	return cfg
}

// The switch on the settings page writes p2p.enable and nothing else, so the
// reloader has to start and stop the node by itself — that was the whole bug
// this policy exists for: enable flipped to true, the config was hot-reloaded
// and the status page kept saying "engine did not start".
func TestDecideP2PStartsOnEnable(t *testing.T) {
	off := p2pTestConfig(false, nil)
	on := p2pTestConfig(true, nil)

	if a := decideP2P(false, app.P2PSettings{}, on); a != p2pStart {
		t.Fatalf("enable flipped on with no node running: got %v, want start", a)
	}
	if a := decideP2P(true, off.P2P.Effective(), off); a != p2pStop {
		t.Fatalf("enable flipped off: got %v, want stop", a)
	}
	if a := decideP2P(false, app.P2PSettings{}, off); a != p2pNoop {
		t.Fatalf("off and stopped: got %v, want noop", a)
	}
	// PostgreSQL is mandatory now, so p2p.enable alone is enough to start.
	if a := decideP2P(false, app.P2PSettings{}, p2pTestConfig(true, nil)); a != p2pStart {
		t.Fatalf("enable alone: got %v, want start", a)
	}
}

// A reload that only rewrites the same values must leave the node alone: the
// settings page saves the whole file on every change, and rebuilding the DHT
// node rebinds the UDP port and re-bootstraps.
func TestDecideP2PNoRestartOnSameSettings(t *testing.T) {
	cfg := p2pTestConfig(true, func(p *app.P2PSettings) {
		p.ListenPort = 6881
		p.Spider.Workers = 4
		p.Federation.BootstrapPeers = []string{"aa11"}
	})
	if a := decideP2P(true, cfg.P2P.Effective(), cfg); a != p2pNoop {
		t.Fatalf("same settings: got %v, want noop", a)
	}

	// Defaults spelled out explicitly are the same settings too.
	explicit := p2pTestConfig(true, func(p *app.P2PSettings) {
		p.ListenPort = 6881
		p.Spider.Workers = 4
		p.Spider.MetadataTimeout = "30s"
		p.Federation.BootstrapPeers = []string{"aa11"}
	})
	if a := decideP2P(true, cfg.P2P.Effective(), explicit); a != p2pNoop {
		t.Fatalf("defaults spelled out: got %v, want noop", a)
	}
}

// Settings the node read once, in p2p.New, need a rebuild; the spider and
// federation switches are read at construction too.
func TestDecideP2PRestartsOnChangedSettings(t *testing.T) {
	baseCfg := p2pTestConfig(true, func(p *app.P2PSettings) {
		p.ListenPort = 6881
		p.Spider.Enable = true
	})
	base := baseCfg.P2P.Effective()
	cases := map[string]func(*app.P2PSettings){
		"listen_port":   func(p *app.P2PSettings) { p.ListenPort = 6882 },
		"external_addr": func(p *app.P2PSettings) { p.ExternalAddr = "203.0.113.9:6881" },
		"spider.queue":  func(p *app.P2PSettings) { p.Spider.QueueSize = 8 },
		"spider.off":    func(p *app.P2PSettings) { p.Spider.Enable = false },
		"fed.interval":  func(p *app.P2PSettings) { p.Federation.PublishInterval = "1m" },
		"fed.peers": func(p *app.P2PSettings) {
			p.Federation.BootstrapPeers = []string{"bb22"}
		},
	}
	for name, mutate := range cases {
		next := baseCfg
		next.P2P.Federation.BootstrapPeers = nil
		mutate(&next.P2P)
		if a := decideP2P(true, base, next); a != p2pRestart {
			t.Errorf("%s changed: got %v, want restart", name, a)
		}
	}
}
