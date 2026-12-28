package pgdb

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"jacorange/storage"
)

var _ storage.QuotaStore = (*DB)(nil)

func scanQuota(row pgx.Row, tracker string) (storage.QuotaState, error) {
	st := storage.QuotaState{Tracker: tracker}
	var blocked *time.Time
	err := row.Scan(&st.Day, &st.Used, &st.SweepUsed, &st.LearnedLimit, &blocked, &st.BlockedReason, &st.UpdatedAt)
	if err != nil {
		return st, err
	}
	if blocked != nil {
		st.BlockedUntil = blocked.UTC()
	}
	return st, nil
}

func (db *DB) LoadQuota(ctx context.Context, tracker string) (storage.QuotaState, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	st, err := scanQuota(db.pool.QueryRow(ctx, `
		SELECT day, used, sweep_used, learned_limit, blocked_until, blocked_reason, updated_at
		  FROM tracker_quotas WHERE tracker = $1`, tracker), tracker)
	if err == pgx.ErrNoRows {
		return storage.QuotaState{Tracker: tracker}, nil
	}
	if err != nil {
		return storage.QuotaState{}, fmt.Errorf("pgdb: load quota %q: %w", tracker, err)
	}
	return st, nil
}

func (db *DB) ReserveQuota(ctx context.Context, tracker, owner, day string, now time.Time) (storage.QuotaReservation, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return storage.QuotaReservation{}, fmt.Errorf("pgdb: reserve quota begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `INSERT INTO tracker_quotas (tracker) VALUES ($1) ON CONFLICT (tracker) DO NOTHING`, tracker); err != nil {
		return storage.QuotaReservation{}, fmt.Errorf("pgdb: reserve quota init: %w", err)
	}
	st, err := scanQuota(tx.QueryRow(ctx, `
		SELECT day, used, sweep_used, learned_limit, blocked_until, blocked_reason, updated_at
		  FROM tracker_quotas WHERE tracker = $1 FOR UPDATE`, tracker), tracker)
	if err != nil {
		return storage.QuotaReservation{}, fmt.Errorf("pgdb: reserve quota select: %w", err)
	}
	allowed, reason := storage.QuotaReserve(&st, owner, day, now)
	var blocked any
	if !st.BlockedUntil.IsZero() {
		blocked = st.BlockedUntil.UTC()
	}
	if st.Day == "" {
		st.Day = day
	}
	st.UpdatedAt = now.UTC()
	_, err = tx.Exec(ctx, `
		UPDATE tracker_quotas
		   SET day = $2, used = $3, sweep_used = $4,
		       blocked_until = $5, blocked_reason = $6, updated_at = $7
		 WHERE tracker = $1`,
		tracker, st.Day, st.Used, st.SweepUsed, blocked, st.BlockedReason, st.UpdatedAt)
	if err != nil {
		return storage.QuotaReservation{}, fmt.Errorf("pgdb: reserve quota update: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return storage.QuotaReservation{}, fmt.Errorf("pgdb: reserve quota commit: %w", err)
	}
	return storage.QuotaReservation{Allowed: allowed, State: st, Reason: reason}, nil
}

func (db *DB) RefundQuota(ctx context.Context, tracker, owner, day string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("pgdb: refund quota begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	st, err := scanQuota(tx.QueryRow(ctx, `
		SELECT day, used, sweep_used, learned_limit, blocked_until, blocked_reason, updated_at
		  FROM tracker_quotas WHERE tracker = $1 FOR UPDATE`, tracker), tracker)
	if err == pgx.ErrNoRows {
		return nil
	}
	if err != nil {
		return fmt.Errorf("pgdb: refund quota select: %w", err)
	}
	storage.QuotaRefund(&st, owner, day)
	_, err = tx.Exec(ctx, `
		UPDATE tracker_quotas
		   SET used = $2, sweep_used = $3, updated_at = $4
		 WHERE tracker = $1`, tracker, st.Used, st.SweepUsed, time.Now().UTC())
	if err != nil {
		return fmt.Errorf("pgdb: refund quota update: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("pgdb: refund quota commit: %w", err)
	}
	return nil
}

func (db *DB) RecordQuotaLimit(ctx context.Context, tracker string, limit int, exact bool) error {
	if limit <= 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, err := db.pool.Exec(ctx, `
		INSERT INTO tracker_quotas (tracker, learned_limit, updated_at)
		VALUES ($1, $2, now())
		ON CONFLICT (tracker) DO UPDATE SET
			learned_limit = CASE
				WHEN $3 THEN EXCLUDED.learned_limit
				WHEN tracker_quotas.learned_limit = 0 THEN EXCLUDED.learned_limit
				ELSE tracker_quotas.learned_limit
			END,
			updated_at = now()`, tracker, limit, exact)
	if err != nil {
		return fmt.Errorf("pgdb: record quota limit %q: %w", tracker, err)
	}
	return nil
}

func (db *DB) BlockQuota(ctx context.Context, tracker string, until time.Time, reason string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, err := db.pool.Exec(ctx, `
		INSERT INTO tracker_quotas (tracker, blocked_until, blocked_reason, updated_at)
		VALUES ($1, $2, $3, now())
		ON CONFLICT (tracker) DO UPDATE SET
			blocked_until = EXCLUDED.blocked_until,
			blocked_reason = EXCLUDED.blocked_reason,
			updated_at = now()`, tracker, until.UTC(), reason)
	if err != nil {
		return fmt.Errorf("pgdb: block quota %q: %w", tracker, err)
	}
	return nil
}
