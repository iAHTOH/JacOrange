package pgdb

import (
	"context"

	"jacorange/storage"
)

// FindByBTIH returns every posting carrying the info-hash. The equality on the
// indexed btih column is served by torrents_btih_idx; rows come back in the
// same deterministic order as OpenRead.
func (db *DB) FindByBTIH(ctx context.Context, btih [20]byte) ([]storage.TorrentDetails, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, db.GetConfig().SearchTimeout())
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rows, err := rowsByBtihQ(ctx, db.pool, btih)
	if err != nil {
		return nil, err
	}
	out := make([]storage.TorrentDetails, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.toMap())
	}
	return out, nil
}
