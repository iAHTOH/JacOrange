package lostfilm

import (
	"sync"
	"testing"

	"jacorange/app"
)

func TestParserConfigHotReloadIsRaceFree(t *testing.T) {
	cfg := app.DefaultConfig()
	cfg.Lostfilm.Host = "https://lostfilm.example"
	p := &Parser{Config: cfg}
	if got := p.config().Lostfilm.Host; got != "https://lostfilm.example" {
		t.Fatalf("initial host = %q", got)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				_ = p.config().Lostfilm.Host
				_ = p.config().Lostfilm.Host
			}
		}()
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				next := cfg
				next.Lostfilm.Host = "https://lostfilm.example/" + string(rune('a'+i))
				p.UpdateConfig(next)
			}
		}(i)
	}
	wg.Wait()
	if p.config().Lostfilm.Host == "" {
		t.Fatal("host disappeared after concurrent config updates")
	}
}
