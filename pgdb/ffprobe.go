package pgdb

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"jacred/filedb"
)

var btihRe = regexp.MustCompile(`(?i)[?&]xt=urn:btih:([A-Z0-9]+)`)

func extractBTIH(magnet string) string {
	m := btihRe.FindStringSubmatch(strings.TrimSpace(magnet))
	if len(m) != 2 {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(m[1]))
}

// FindTorrentKeyByMagnet is the SQL counterpart of the file scan: exact magnet
// first, then by info-hash.
func (db *DB) FindTorrentKeyByMagnet(magnet string) string {
	magnet = strings.TrimSpace(magnet)
	if magnet == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var key string
	err := db.pool.QueryRow(ctx,
		`SELECT bucket_key FROM torrents WHERE lower(magnet) = lower($1) LIMIT 1`, magnet).Scan(&key)
	if err == nil && key != "" {
		return key
	}
	if hash := extractBTIH(magnet); hash != "" {
		err = db.pool.QueryRow(ctx,
			`SELECT bucket_key FROM torrents WHERE magnet ILIKE '%' || $1 || '%' LIMIT 1`, hash).Scan(&key)
		if err == nil && key != "" {
			return key
		}
	}
	return ""
}

// UpdateTorrentFfprobeInfo writes the tracks analyzer's verdict back to the
// record. Mirrors filedb: only the touched fields change, and the bucket's
// update time moves forward so sync clients see the new data.
func (db *DB) UpdateTorrentFfprobeInfo(torrentKey, magnet string, ffprobeTryingData int, ffprobe any, languages []string) error {
	if strings.TrimSpace(torrentKey) == "" || strings.TrimSpace(magnet) == "" {
		return errors.New("torrentKey and magnet are required")
	}
	mu := db.lockKey(torrentKey)
	mu.Lock()
	defer mu.Unlock()

	bucket, err := db.OpenRead(torrentKey)
	if err != nil {
		return err
	}
	var targetURL string
	var target filedb.TorrentDetails
	targetHash := extractBTIH(magnet)
	for u, t := range bucket {
		tm := strings.TrimSpace(valueString(t["magnet"]))
		if tm == "" {
			continue
		}
		if strings.EqualFold(tm, magnet) || (targetHash != "" && extractBTIH(tm) == targetHash) {
			targetURL, target = u, t
			break
		}
	}
	if target == nil {
		return fmt.Errorf("torrent with magnet not found in key %s", torrentKey)
	}

	updated := false
	if valueInt(target["ffprobe_tryingdata"]) != ffprobeTryingData {
		target["ffprobe_tryingdata"] = ffprobeTryingData
		updated = true
	}
	if ffprobe != nil {
		target["ffprobe"] = ffprobe
		updated = true
	}
	if languages != nil {
		uniq := map[string]struct{}{}
		out := make([]string, 0, len(languages))
		for _, l := range languages {
			l = strings.TrimSpace(strings.ToLower(l))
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
		if len(out) > 0 {
			target["languages"] = out
		} else {
			delete(target, "languages")
		}
		updated = true
	}
	if !updated {
		return nil
	}
	now := time.Now().UTC()
	target["updateTime"] = now.Format(time.RFC3339Nano)
	bucket[targetURL] = target
	return db.saveBucketLocked(torrentKey, bucket, now)
}
