package app

import (
	"strings"
	"testing"
	"time"
)

func TestSearchTimeoutDefaultsAndParsing(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.SearchTimeoutMs != DefaultSearchTimeoutMs {
		t.Fatalf("DefaultConfig.SearchTimeoutMs = %d, want %d", cfg.SearchTimeoutMs, DefaultSearchTimeoutMs)
	}
	if got := cfg.SearchTimeout(); got != 10*time.Second {
		t.Fatalf("default SearchTimeout = %s, want 10s", got)
	}

	var parsed Config
	parseYAMLIntoConfig("search_timeout_ms: 1500\n", &parsed)
	if parsed.SearchTimeoutMs != 1500 {
		t.Errorf("search_timeout_ms = %d, want 1500", parsed.SearchTimeoutMs)
	}
	if got := parsed.SearchTimeout(); got != 1500*time.Millisecond {
		t.Errorf("SearchTimeout = %s, want 1.5s", got)
	}

	parseYAMLIntoConfig("search_timeout: 2s\n", &parsed)
	if parsed.SearchTimeoutMs != 2000 {
		t.Errorf("search_timeout: 2s -> %d ms, want 2000", parsed.SearchTimeoutMs)
	}

	out := MarshalYAML(cfg)
	if !strings.Contains(out, "search_timeout_ms: 10000") {
		t.Errorf("MarshalYAML не записал search_timeout_ms:\n%s", out)
	}
	var back Config
	parseYAMLIntoConfig(out, &back)
	if back.SearchTimeoutMs != cfg.SearchTimeoutMs {
		t.Errorf("после round-trip SearchTimeoutMs = %d, want %d", back.SearchTimeoutMs, cfg.SearchTimeoutMs)
	}
}

func TestSearchTimeoutFallsBackToDefault(t *testing.T) {
	if got := (Config{}).SearchTimeout(); got != 10*time.Second {
		t.Fatalf("zero config SearchTimeout = %s, want 10s", got)
	}
	if got := (Config{SearchTimeoutMs: -5}).SearchTimeout(); got != 10*time.Second {
		t.Fatalf("negative SearchTimeoutMs -> %s, want 10s", got)
	}
}
