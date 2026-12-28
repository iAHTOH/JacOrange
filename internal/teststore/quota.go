package teststore

import (
	"context"
	"time"

	"jacorange/storage"
)

var _ storage.QuotaStore = (*Store)(nil)

func (s *Store) LoadQuota(_ context.Context, tracker string) (storage.QuotaState, error) {
	s.quotaMu.Lock()
	defer s.quotaMu.Unlock()
	if s.quotas == nil {
		return storage.QuotaState{Tracker: tracker}, nil
	}
	st, ok := s.quotas[tracker]
	if !ok {
		return storage.QuotaState{Tracker: tracker}, nil
	}
	return st, nil
}

func (s *Store) ReserveQuota(_ context.Context, tracker, owner, day string, now time.Time) (storage.QuotaReservation, error) {
	s.quotaMu.Lock()
	defer s.quotaMu.Unlock()
	if s.quotas == nil {
		s.quotas = map[string]storage.QuotaState{}
	}
	st := s.quotas[tracker]
	st.Tracker = tracker
	allowed, reason := storage.QuotaReserve(&st, owner, day, now)
	s.quotas[tracker] = st
	return storage.QuotaReservation{Allowed: allowed, State: st, Reason: reason}, nil
}

func (s *Store) RefundQuota(_ context.Context, tracker, owner, day string) error {
	s.quotaMu.Lock()
	defer s.quotaMu.Unlock()
	st, ok := s.quotas[tracker]
	if !ok {
		return nil
	}
	storage.QuotaRefund(&st, owner, day)
	s.quotas[tracker] = st
	return nil
}

func (s *Store) RecordQuotaLimit(_ context.Context, tracker string, limit int, exact bool) error {
	s.quotaMu.Lock()
	defer s.quotaMu.Unlock()
	if s.quotas == nil {
		s.quotas = map[string]storage.QuotaState{}
	}
	st := s.quotas[tracker]
	st.Tracker = tracker
	storage.QuotaRecordLimit(&st, limit, exact)
	s.quotas[tracker] = st
	return nil
}

func (s *Store) BlockQuota(_ context.Context, tracker string, until time.Time, reason string) error {
	s.quotaMu.Lock()
	defer s.quotaMu.Unlock()
	if s.quotas == nil {
		s.quotas = map[string]storage.QuotaState{}
	}
	st := s.quotas[tracker]
	st.Tracker = tracker
	storage.QuotaBlock(&st, until, reason)
	s.quotas[tracker] = st
	return nil
}
