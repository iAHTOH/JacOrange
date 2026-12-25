package pgdb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"jacorange/core"
)

// FindTorrentKeyByMagnet locates the bucket a torrent is filed under. The
// magnet's info-hash is indexed (`torrents.btih`), so this is a single lookup;
// a magnet that decodes to nothing (or a store that has never seen the hash)
// falls back to an exact match on the stored magnet.
func (db *DB) FindTorrentKeyByMagnet(magnet string) string {
	magnet = strings.TrimSpace(magnet)
	if magnet == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if btih, ok := core.MagnetBTIH(magnet); ok {
		var key string
		err := db.pool.QueryRow(ctx,
			`SELECT bucket_key FROM torrents WHERE btih = $1 LIMIT 1`, btih[:]).Scan(&key)
		if err == nil {
			return key
		}
	}
	var key string
	err := db.pool.QueryRow(ctx,
		`SELECT bucket_key FROM torrents WHERE lower(magnet) = lower($1) LIMIT 1`, magnet).Scan(&key)
	if err != nil {
		return ""
	}
	return key
}

// UpdateTorrentFfprobeInfo stores the tracks analyzer's verdict on a torrent:
// the attempt counter, the ffprobe summary and the languages it heard.
//
// The three fields have no columns of their own — they live in raw_meta — and
// the update is keyed by the info-hash rather than by the bucket, so it lands
// on every posting of the torrent and a parser re-parsing the bucket cannot
// undo a probe (the record it saves carries the probe it read back).
func (db *DB) UpdateTorrentFfprobeInfo(torrentKey, magnet string, ffprobeTryingData int, ffprobe any, languages []string) error {
	if strings.TrimSpace(magnet) == "" {
		return errors.New("magnet is required")
	}
	btih, ok := core.MagnetBTIH(magnet)
	if !ok {
		return fmt.Errorf("magnet %q carries no info-hash", magnet)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	rows, err := rowsByBtih(ctx, tx, btih)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		return fmt.Errorf("torrent %s not found", core.EncodeBTIH(btih))
	}
	langs := normalizeLanguages(languages)
	now := time.Now().UTC()
	changed := false
	for _, r := range rows {
		meta := map[string]any{}
		if len(r.RawMeta) > 0 {
			_ = json.Unmarshal(r.RawMeta, &meta)
		}
		updated := false
		if existing, ok := meta["ffprobe_tryingdata"]; !ok || asInt(existing) != ffprobeTryingData {
			meta["ffprobe_tryingdata"] = ffprobeTryingData
			updated = true
		}
		if ffprobe != nil {
			meta["ffprobe"] = ffprobe
			updated = true
		}
		if langs != nil && !equalStrings(asStringSlice(meta["languages"]), langs) {
			meta["languages"] = langs
			updated = true
		}
		if !updated {
			continue
		}
		rawMeta, err := json.Marshal(meta)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE torrents
			   SET raw_meta = $2, update_time = $3,
			       seq_id = nextval('torrents_seq_id_seq')
			 WHERE url = $1`, r.URL, rawMeta, now); err != nil {
			return err
		}
		changed = true
	}
	if !changed {
		return nil
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	return nil
}

// normalizeLanguages lower-cases, dedupes and sorts the analyzer's language
// list. A nil result means "the analyzer said nothing", which leaves the
// stored list alone; an empty non-nil slice would clear it.
func normalizeLanguages(in []string) []string {
	if in == nil {
		return nil
	}
	uniq := map[string]struct{}{}
	out := make([]string, 0, len(in))
	for _, l := range in {
		l = strings.ToLower(strings.TrimSpace(l))
		if l == "" {
			continue
		}
		if _, ok := uniq[l]; ok {
			continue
		}
		uniq[l] = struct{}{}
		out = append(out, l)
	}
	sort.Strings(out)
	return out
}

// ensure pgx stays referenced when the file is compiled with build tags that
// drop the transaction helpers above.
var _ = pgx.ErrNoRows
