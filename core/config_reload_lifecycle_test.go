package core

import (
	"testing"
	"time"

	"jacorange/app"
)

func TestFetcherUpdateConfigClearsFlareCacheOnSolverChange(t *testing.T) {
	prev := currentFlareConfig()
	defer InitFlareService(prev)

	cfg := app.DefaultConfig()
	cfg.FlareSolverr.Enable = true
	f := NewFetcher(cfg)
	domain := "example.org"
	f.flareMu.Lock()
	f.flareCache[domain] = &flareSession{
		cookies: "cf_clearance=old", userAgent: "UA", obtained: time.Now(),
	}
	f.flareMu.Unlock()

	next := cfg
	next.FlareSolverr.URL = "http://new-solver.internal:8191/v1"
	f.UpdateConfig(next)

	if got := f.getFlareSession(domain); got != nil {
		t.Fatalf("stale flare session survived solver change: %+v", got)
	}
}

func TestFetcherUpdateConfigClearsFlareCacheOnProxyChange(t *testing.T) {
	cfg := app.DefaultConfig()
	f := NewFetcher(cfg)
	domain := "proxy.example"
	f.flareMu.Lock()
	f.flareCache[domain] = &flareSession{
		cookies: "cf_clearance=old", userAgent: "UA", obtained: time.Now(),
	}
	f.flareMu.Unlock()

	next := cfg
	next.GlobalProxy = []app.ProxySettings{{
		Pattern: "", List: []string{"socks5://127.0.0.1:9050"},
	}}
	f.UpdateConfig(next)

	if got := f.getFlareSession(domain); got != nil {
		t.Fatalf("stale flare session survived proxy change: %+v", got)
	}
}

func TestFetcherUpdateConfigResetsTLSCacheOnTrackerProxyChange(t *testing.T) {
	ResetTLSClientCache()
	t.Cleanup(ResetTLSClientCache)

	cfg := app.DefaultConfig()
	f := NewFetcher(cfg)
	if _, err := clientFor(FetchProfile{}); err != nil {
		t.Fatalf("clientFor: %v", err)
	}
	tlsClientMu.RLock()
	if len(tlsClientCache) == 0 {
		tlsClientMu.RUnlock()
		t.Fatal("setup: TLS client cache is empty")
	}
	tlsClientMu.RUnlock()

	next := cfg
	next.Selezen.UseProxy = true
	f.UpdateConfig(next)

	tlsClientMu.RLock()
	after := len(tlsClientCache)
	tlsClientMu.RUnlock()
	if after != 0 {
		t.Fatalf("TLS client cache has %d entries after tracker proxy change, want 0", after)
	}
}

func TestFetcherUpdateConfigClearsFlareSessionsOnDisable(t *testing.T) {
	prev := currentFlareConfig()
	defer InitFlareService(prev)

	cfg := app.DefaultConfig()
	cfg.FlareSolverr.Enable = true
	f := NewFetcher(cfg)
	f.flareMu.Lock()
	f.flareCache["off.example"] = &flareSession{
		cookies: "cf_clearance=old", userAgent: "UA", obtained: time.Now(),
	}
	f.flareMu.Unlock()

	next := cfg
	next.FlareSolverr.Enable = false
	f.UpdateConfig(next)
	if got := f.getFlareSession("off.example"); got != nil {
		t.Fatalf("stale flare session survived disabling solver: %+v", got)
	}
}

func TestFetcherGetConfigIsDeepCopy(t *testing.T) {
	cfg := app.DefaultConfig()
	cfg.GlobalProxy = []app.ProxySettings{{Pattern: "x", List: []string{"socks5://127.0.0.1:9050"}}}
	f := NewFetcher(cfg)
	got := f.GetConfig()
	got.GlobalProxy[0].List[0] = "mutated"
	if f.GetConfig().GlobalProxy[0].List[0] != "socks5://127.0.0.1:9050" {
		t.Fatal("Fetcher.GetConfig shares proxy slice backing storage")
	}
}
