package lostfilm

import (
	"context"
	"errors"
	"testing"

	"jacorange/storage"
)

type statsFixtureStore struct {
	storage.Store
	stats   storage.TrackerStats
	err     error
	tracker string
	ctxErr  error
}

func (s *statsFixtureStore) StatsByTracker(ctx context.Context, tracker string) (storage.TrackerStats, error) {
	s.tracker = tracker
	s.ctxErr = ctx.Err()
	if s.err != nil {
		return storage.TrackerStats{}, s.err
	}
	return s.stats, nil
}

// Stats must ask the store for the tracker summary and keep the API limits:
// at most 50 keys plus the remainder in KeysMore.
func TestStatsUsesStatsByTracker(t *testing.T) {
	keys := make([]string, 55)
	for i := range keys {
		keys[i] = "key" + string(rune('a'+i%26))
	}
	store := &statsFixtureStore{
		stats: storage.TrackerStats{
			Tracker:       "lostfilm",
			Total:         60,
			WithMagnet:    57,
			WithoutMagnet: 3,
			Keys:          keys,
			KeysCount:     55,
		},
	}
	p := &Parser{DB: store}
	got := p.Stats()

	if store.tracker != "lostfilm" {
		t.Errorf("StatsByTracker tracker = %q, want lostfilm", store.tracker)
	}
	if store.ctxErr != nil {
		t.Errorf("StatsByTracker context already cancelled: %v", store.ctxErr)
	}
	if got.Total != 60 || got.WithMagnet != 57 || got.WithoutMagnet != 3 {
		t.Errorf("counts = %d/%d/%d, want 60/57/3", got.Total, got.WithMagnet, got.WithoutMagnet)
	}
	if got.KeysCount != 55 {
		t.Errorf("KeysCount = %d, want 55", got.KeysCount)
	}
	if len(got.Keys) != 50 {
		t.Errorf("len(Keys) = %d, want 50", len(got.Keys))
	}
	if got.KeysMore != 5 {
		t.Errorf("KeysMore = %d, want 5", got.KeysMore)
	}
	if len(got.Keys) == 50 && (got.Keys[0] != keys[0] || got.Keys[49] != keys[49]) {
		t.Errorf("Keys = first %q last %q, want first %q last %q", got.Keys[0], got.Keys[49], keys[0], keys[49])
	}
}

func TestStatsReturnsEmptyOnStoreError(t *testing.T) {
	p := &Parser{DB: &statsFixtureStore{err: errors.New("boom")}}
	got := p.Stats()
	if got.Total != 0 || got.WithMagnet != 0 || got.WithoutMagnet != 0 || got.KeysCount != 0 || len(got.Keys) != 0 {
		t.Errorf("error result = %+v, want zero stats", got)
	}
}
