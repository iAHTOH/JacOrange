package core

import (
	"sync"
	"testing"

	"jacorange/app"
)

func TestFetcherUpdateConfigResetsTLSCacheOnProxyChange(t *testing.T) {
	ResetTLSClientCache()
	cfg := app.DefaultConfig()
	f := NewFetcher(cfg)
	if _, err := clientFor(FetchProfile{}); err != nil {
		t.Fatalf("clientFor: %v", err)
	}
	tlsClientMu.RLock()
	before := len(tlsClientCache)
	tlsClientMu.RUnlock()
	if before == 0 {
		t.Fatal("setup: cache is empty")
	}

	next := cfg
	next.GlobalProxy = []app.ProxySettings{{
		Pattern: "", UseAuth: true, Username: "u", Password: "p",
		List: []string{"socks5://127.0.0.1:9050"},
	}}
	f.UpdateConfig(next)
	tlsClientMu.RLock()
	after := len(tlsClientCache)
	tlsClientMu.RUnlock()
	if after != 0 {
		t.Fatalf("TLS client cache has %d entries after proxy change, want 0", after)
	}
}

func TestFetcherConfigHotReloadIsRaceFree(t *testing.T) {
	base := app.DefaultConfig()
	f := NewFetcher(base)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				_ = f.GetConfig().ListenPort
				_ = f.GetConfig().GlobalProxy
			}
		}()
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				c := base
				c.ListenPort = 9000 + i + j
				if j%2 == 0 {
					c.GlobalProxy = []app.ProxySettings{{List: []string{"socks5://127.0.0.1:9050"}}}
				}
				f.UpdateConfig(c)
			}
		}(i)
	}
	wg.Wait()
}

func TestFlareServiceConfigHotUpdateIsRaceFree(t *testing.T) {
	prev := currentFlareConfig()
	defer InitFlareService(prev)
	cfg := app.DefaultConfig().FlareSolverr
	cfg.Enable = false
	cfg.MaxTimeout = 12345
	InitFlareService(cfg)

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				InitFlareService(cfg)
				_ = flareServiceEnabled()
				_ = flareMaxTimeout()
				_ = getFlareService()
			}
		}()
	}
	wg.Wait()
	if got := flareMaxTimeout(); got != 12345 {
		t.Fatalf("flareMaxTimeout = %d, want 12345", got)
	}
}
