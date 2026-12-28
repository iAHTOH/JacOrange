package app

import (
	"reflect"
	"testing"
)

func TestLiveSearchSectionParses(t *testing.T) {
	var cfg Config
	parseYAMLIntoConfig("livesearch:\n  enable: true\n  timeout_ms: 4500\n  cache_seconds: 120\n  trackers: [\"rutracker\", \"kinozal\"]\n", &cfg)
	if !cfg.LiveSearch.Enable || cfg.LiveSearch.TimeoutMs != 4500 || cfg.LiveSearch.CacheSeconds != 120 {
		t.Fatalf("livesearch scalars not parsed: %+v", cfg.LiveSearch)
	}
	if want := []string{"rutracker", "kinozal"}; !reflect.DeepEqual(cfg.LiveSearch.Trackers, want) {
		t.Errorf("trackers = %v, want %v", cfg.LiveSearch.Trackers, want)
	}
}

func TestLiveSearchTrackersBlockList(t *testing.T) {
	var cfg Config
	parseYAMLIntoConfig("livesearch:\n  enable: true\n  trackers:\n    - kinozal\n    - nnmclub\n", &cfg)
	if want := []string{"kinozal", "nnmclub"}; !reflect.DeepEqual(cfg.LiveSearch.Trackers, want) {
		t.Errorf("block list trackers = %v, want %v", cfg.LiveSearch.Trackers, want)
	}
}

// The section has to survive a settings save, or the UI would silently switch
// the feature off the next time anything is changed.
func TestLiveSearchRoundTrip(t *testing.T) {
	cfg := DefaultConfig()
	cfg.LiveSearch = LiveSearchSettings{Enable: true, TimeoutMs: 6000, CacheSeconds: 60, Trackers: []string{"kinozal", "rutracker"}}
	var parsed Config
	parseYAMLIntoConfig(MarshalYAML(cfg), &parsed)
	if !reflect.DeepEqual(parsed.LiveSearch, cfg.LiveSearch) {
		t.Errorf("livesearch lost on round trip: %+v", parsed.LiveSearch)
	}
}

func TestLiveSearchDefaultsAreOff(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.LiveSearch.Enable {
		t.Error("livesearch must be off by default: it puts client traffic on the trackers")
	}
	if cfg.LiveSearch.TimeoutMs != DefaultLiveSearchTimeoutMs || cfg.LiveSearch.CacheSeconds != DefaultLiveSearchCacheSeconds {
		t.Errorf("unexpected defaults: %+v", cfg.LiveSearch)
	}
}
