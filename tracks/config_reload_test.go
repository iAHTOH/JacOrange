package tracks

import (
	"testing"

	"jacorange/app"
	"jacorange/internal/teststore"
)

func TestManagerPicksUpStoreConfigHotReload(t *testing.T) {
	cfg := app.DefaultConfig()
	store := teststore.New(cfg, t.TempDir())
	m := NewManager(cfg, store, nil, t.TempDir(), nil)
	if got := m.currentConfig().TracksAttempt; got != cfg.TracksAttempt {
		t.Fatalf("initial TracksAttempt = %d, want %d", got, cfg.TracksAttempt)
	}
	next := cfg
	next.Tracks = true
	next.TracksAttempt = 9
	next.TracksInterval.Task0 = 17
	store.SetConfig(next)
	if got := m.currentConfig(); !got.Tracks || got.TracksAttempt != 9 || got.TracksInterval.Task0 != 17 {
		t.Fatalf("manager did not pick up store config: %+v", got)
	}
	explicit := next
	explicit.TracksAttempt = 11
	m.UpdateConfig(explicit)
	if got := m.currentConfig().TracksAttempt; got != 11 {
		t.Fatalf("UpdateConfig attempt = %d, want 11", got)
	}
}
