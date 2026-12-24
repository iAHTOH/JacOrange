package app

import "testing"

// The solve limit has to survive a save/load round trip, or a deployment that
// set max_concurrent_solves: 1 (a small NAS serializing solves) silently goes
// back to the default on the next settings save.
func TestBrowserSolveLimitRoundTrip(t *testing.T) {
	cfg := DefaultConfig()
	cfg.FlareSolverr.MaxConcurrentSolves = 1
	var parsed Config
	parseYAMLIntoConfig(MarshalYAML(cfg), &parsed)
	if parsed.FlareSolverr.MaxConcurrentSolves != 1 {
		t.Fatal("browser solve limit was lost while saving settings")
	}
}

// The retired flaresolverr_go block still has to be readable: an existing
// init.yaml carries max_concurrent_solves there, and cmd/main.go falls back to
// it when the new section leaves the field at 0.
func TestLegacyFlareSolverrGoBlockStillParses(t *testing.T) {
	var cfg Config
	parseYAMLIntoConfig("flaresolverr_go:\n  max_concurrent_solves: 1\n  headless: false\n  browser_backend: cloakbrowser\n", &cfg)
	if cfg.FlareSolverrGo.MaxConcurrentSolves != 1 {
		t.Errorf("legacy max_concurrent_solves = %d, want 1", cfg.FlareSolverrGo.MaxConcurrentSolves)
	}
}
