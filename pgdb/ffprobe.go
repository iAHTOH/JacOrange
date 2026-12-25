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
	"jacorange/internal/p2p"
)

// FindTorrentKeyByMagnet locates the bucket a torrent is filed under. With the
// btih-keyed schema this is a single indexed lookup: the magnet's info-hash is
// the primary key.
func (db *DB) FindTorrentKeyByMagnet(magnet string) string {
	magnet = strings.TrimSpace(magnet)
	if magnet == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if btih, ok := core.MagnetBTIH(magnet); ok {
		var sn, so string
		err := db.pool.QueryRow(ctx,
			`SELECT search_name, search_orig_name FROM jacorange_torrents WHERE btih = $1`,
			btih[:]).Scan(&sn, &so)
		if err == nil {
			return torrentKey(sn, so)
		}
	}
	// A magnet without a decodable info-hash (or one the store has never seen)
	// still deserves a chance: the analyzer may hold the exact link a parser
	// wrote, which is what the source rows keep.
	var sn, so string
	err := db.pool.QueryRow(ctx, `
		SELECT t.search_name, t.search_orig_name
		  FROM jacorange_torrent_sources s
		  JOIN jacorange_torrents t ON t.btih = s.btih
		 WHERE lower(s.magnet) = lower($1)
		 LIMIT 1`, magnet).Scan(&sn, &so)
	if err != nil {
		return ""
	}
	return torrentKey(sn, so)
}

// UpdateTorrentFfprobeInfo stores the tracks analyzer's verdict on a torrent:
// the attempt counter, the ffprobe summary and the languages it heard. These
// three fields belong to the analyzer — they are written directly by info-hash,
// not through the bucket round trip, so a parser re-parsing the bucket cannot
// undo a probe (see mergeMeta).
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

	if err := lockHashes(ctx, tx, [][20]byte{btih}); err != nil {
		return err
	}
	rec, err := loadOne(ctx, tx, btih)
	if err != nil {
		return err
	}
	if rec == nil {
		return fmt.Errorf("torrent %s not found", core.EncodeBTIH(btih))
	}

	meta := rec.RawMeta
	if meta == nil {
		meta = map[string]any{}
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
	languages = normalizeLanguages(languages)
	if languages != nil {
		if !equalStrings(rec.Languages, languages) {
			rec.Languages = languages
			updated = true
		}
	}
	if !updated {
		return nil
	}
	rawMeta, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE jacorange_torrents
		   SET raw_meta = $2, languages = $3,
		       updated_at = now(), seq_id = nextval('jacorange_torrents_seq_id_seq')
		 WHERE btih = $1`, btih[:], rawMeta, emptyIfNil(rec.Languages)); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	db.invalidateMaster()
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

// loadOne reads a single torrent row inside a transaction.
func loadOne(ctx context.Context, tx pgx.Tx, btih [20]byte) (*p2p.Record, error) {
	recs, err := loadRecords(ctx, tx, [][20]byte{btih})
	if err != nil {
		return nil, err
	}
	rec, ok := recs[btih]
	if !ok {
		return nil, nil
	}
	return &rec, nil
}
