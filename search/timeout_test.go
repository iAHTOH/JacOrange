package search

import (
	"context"
	"errors"
	"testing"
	"time"

	"jacorange/app"
	"jacorange/storage"
)

// blockingSource ждёт отмены контекста в OpenReadMany: так проверяется, что
// таймаут поиска реально доходит до чтения из хранилища, а не остаётся
// фиктивным параметром.
type blockingSource struct {
	fakeSource
	started chan struct{}
}

func (b *blockingSource) OpenReadMany(ctx context.Context, keys []string) (map[string]map[string]storage.TorrentDetails, error) {
	if b.started != nil {
		select {
		case b.started <- struct{}{}:
		default:
		}
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestSearchOperationsApplyConfiguredTimeout(t *testing.T) {
	cases := []struct {
		name string
		run  func(context.Context, storage.BucketSource) error
	}{
		{
			name: "SearchWith",
			run: func(ctx context.Context, src storage.BucketSource) error {
				_, err := SearchWithContext(ctx, src, "", "Матрица", "", 0, 0)
				return err
			},
		},
		{
			name: "JackettSearchWith",
			run: func(ctx context.Context, src storage.BucketSource) error {
				_, err := JackettSearchWithContext(ctx, src, storage.SearchParams{Title: "Матрица"})
				return err
			},
		},
		{
			name: "TorrentsSearchWith",
			run: func(ctx context.Context, src storage.BucketSource) error {
				_, err := TorrentsSearchWithContext(ctx, src, storage.TorrentsParams{Search: "Матрица"})
				return err
			},
		},
		{
			name: "QualitysWith",
			run: func(ctx context.Context, src storage.BucketSource) error {
				_, err := QualitysWithContext(ctx, src, "Матрица", "", "", 1, 10)
				return err
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := app.DefaultConfig()
			cfg.SearchTimeoutMs = 25
			src := &blockingSource{fakeSource: *newFakeSource(cfg)}
			// Торрент-поиску нужен хотя бы один ключ в master-индексе.
			src.master["матрица:matrix"] = storage.TorrentInfo{UpdateTime: time.Now()}
			started := time.Now()
			err := tc.run(context.Background(), src)
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("err = %v, want context.DeadlineExceeded", err)
			}
			if elapsed := time.Since(started); elapsed > time.Second {
				t.Fatalf("search took %s, configured timeout was 25ms", elapsed)
			}
		})
	}
}
