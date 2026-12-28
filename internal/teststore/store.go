// Package teststore предоставляет in-memory реализацию storage.Store для
// тестов, не зависящую от PostgreSQL.
package teststore

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"jacorange/app"
	"jacorange/core"
	"jacorange/internal/convert"
	"jacorange/search"
	"jacorange/storage"
)

const keyShardCount = 64

// Store — потокобезопасное in-memory хранилище с той же bucket-семантикой,
// что и боевые бэкенды: SaveBucket заменяет всю корзину и вычисляет
// производные поля через storage.UpdateFullDetails.
type Store struct {
	cfgMu   sync.RWMutex
	cfg     app.Config
	dataDir string

	mu      sync.RWMutex
	buckets map[string]map[string]storage.TorrentDetails
	master  map[string]storage.TorrentInfo
	// btihIndex maps an info-hash to "<bucketKey>\x00<url>" entries, so
	// FindByBTIH is an index lookup like PostgreSQL's torrents_btih_idx rather
	// than a walk over every bucket.
	btihIndex map[[20]byte]map[string]struct{}

	shards [keyShardCount]sync.Mutex

	quotaMu sync.Mutex
	quotas  map[string]storage.QuotaState
}

var (
	_ storage.Store        = (*Store)(nil)
	_ storage.BucketSource = (*Store)(nil)
	_ storage.StatsSource  = (*Store)(nil)
	_ storage.QuotaStore   = (*Store)(nil)
)

// New создаёт пустое тестовое хранилище.
func New(cfg app.Config, dataDir string) *Store {
	return &Store{
		cfg:       cfg,
		dataDir:   dataDir,
		buckets:   map[string]map[string]storage.TorrentDetails{},
		master:    map[string]storage.TorrentInfo{},
		btihIndex: map[[20]byte]map[string]struct{}{},
	}
}

func (s *Store) shard(key string) *sync.Mutex {
	var h uint32 = 2166136261
	for i := 0; i < len(key); i++ {
		h ^= uint32(key[i])
		h *= 16777619
	}
	return &s.shards[h%keyShardCount]
}

func (s *Store) GetConfig() app.Config {
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	return app.CloneConfig(s.cfg)
}

func (s *Store) SetConfig(cfg app.Config) {
	cfg = app.CloneConfig(cfg)
	s.cfgMu.Lock()
	s.cfg = cfg
	s.cfgMu.Unlock()
}

func (s *Store) DataDirPath() string { return s.dataDir }

func (s *Store) KeyDb(name, original string) string { return core.NameToHash(name, original) }

func deepCopyBucket(src map[string]storage.TorrentDetails) map[string]storage.TorrentDetails {
	dst := make(map[string]storage.TorrentDetails, len(src))
	for k, rec := range src {
		dst[k] = cloneRecord(rec)
	}
	return dst
}

func cloneRecord(src storage.TorrentDetails) storage.TorrentDetails {
	if src == nil {
		return nil
	}
	dst := make(storage.TorrentDetails, len(src))
	for k, v := range src {
		switch vv := v.(type) {
		case []any:
			cp := append([]any(nil), vv...)
			dst[k] = cp
		case []string:
			cp := append([]string(nil), vv...)
			dst[k] = cp
		case []int:
			cp := append([]int(nil), vv...)
			dst[k] = cp
		default:
			dst[k] = v
		}
	}
	return dst
}

func (s *Store) OpenRead(key string) (map[string]storage.TorrentDetails, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	b, ok := s.buckets[key]
	if !ok || len(b) == 0 {
		return nil, os.ErrNotExist
	}
	return deepCopyBucket(b), nil
}

func (s *Store) OpenReadMany(ctx context.Context, keys []string) (map[string]map[string]storage.TorrentDetails, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := make(map[string]map[string]storage.TorrentDetails, len(keys))
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, key := range keys {
		b, ok := s.buckets[key]
		if !ok || len(b) == 0 {
			continue
		}
		out[key] = deepCopyBucket(b)
	}
	return out, nil
}

func (s *Store) OpenReadNoCache(key string) (map[string]storage.TorrentDetails, error) {
	return s.OpenRead(key)
}

func (s *Store) OpenReadOrEmpty(key string) (map[string]storage.TorrentDetails, error) {
	b, err := s.OpenRead(key)
	if err == nil {
		return b, nil
	}
	if os.IsNotExist(err) {
		return map[string]storage.TorrentDetails{}, nil
	}
	return nil, err
}

func (s *Store) OpenReadOrEmptyLocked(key string) (map[string]storage.TorrentDetails, func(), error) {
	mu := s.shard(key)
	mu.Lock()
	b, err := s.OpenReadOrEmpty(key)
	if err != nil {
		mu.Unlock()
		return nil, func() {}, err
	}
	return b, mu.Unlock, nil
}

func (s *Store) SaveBucket(key string, bucket map[string]storage.TorrentDetails, updatedAt time.Time) error {
	for _, t := range bucket {
		storage.UpdateFullDetails(t)
	}
	mu := s.shard(key)
	mu.Lock()
	defer mu.Unlock()
	return s.saveLocked(key, bucket, updatedAt)
}

func (s *Store) SaveBucketUnlocked(key string, bucket map[string]storage.TorrentDetails, updatedAt time.Time) error {
	for _, t := range bucket {
		storage.UpdateFullDetails(t)
	}
	return s.saveLocked(key, bucket, updatedAt)
}

func (s *Store) saveLocked(key string, bucket map[string]storage.TorrentDetails, updatedAt time.Time) error {
	if strings.TrimSpace(key) == "" {
		return nil
	}
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}
	updatedAt = updatedAt.UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.btihIndex == nil {
		s.btihIndex = map[[20]byte]map[string]struct{}{}
	}
	for url, t := range s.buckets[key] {
		s.unindexBTIHLocked(key, url, t)
	}
	if len(bucket) == 0 {
		delete(s.buckets, key)
		delete(s.master, key)
		return nil
	}
	s.buckets[key] = deepCopyBucket(bucket)
	s.master[key] = storage.TorrentInfo{UpdateTime: updatedAt, FileTime: storage.ToFileTimeUTC(updatedAt)}
	for url, t := range bucket {
		s.indexBTIHLocked(key, url, t)
	}
	return nil
}

func (s *Store) indexBTIHLocked(key, url string, t storage.TorrentDetails) {
	btih, ok := core.MagnetBTIH(asString(t["magnet"]))
	if !ok {
		return
	}
	entry := key + "\x00" + url
	set := s.btihIndex[btih]
	if set == nil {
		set = map[string]struct{}{}
		s.btihIndex[btih] = set
	}
	set[entry] = struct{}{}
}

func (s *Store) unindexBTIHLocked(key, url string, t storage.TorrentDetails) {
	btih, ok := core.MagnetBTIH(asString(t["magnet"]))
	if !ok {
		return
	}
	entry := key + "\x00" + url
	if set := s.btihIndex[btih]; set != nil {
		delete(set, entry)
		if len(set) == 0 {
			delete(s.btihIndex, btih)
		}
	}
}

func (s *Store) MasterEntries() map[string]storage.TorrentInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]storage.TorrentInfo, len(s.master))
	for k, v := range s.master {
		out[k] = v
	}
	return out
}

func (s *Store) UnorderedMasterEntries() []storage.MasterEntry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]storage.MasterEntry, 0, len(s.master))
	for k, v := range s.master {
		out = append(out, storage.MasterEntry{Key: k, Value: v})
	}
	return out
}

func (s *Store) OrderedMasterEntries() []storage.MasterEntry {
	out := s.UnorderedMasterEntries()
	sort.Slice(out, func(i, j int) bool {
		if out[i].Value.FileTime != out[j].Value.FileTime {
			return out[i].Value.FileTime < out[j].Value.FileTime
		}
		return out[i].Key < out[j].Key
	})
	return out
}

func (s *Store) sortedKeysLocked() []string {
	keys := make([]string, 0, len(s.master))
	for k := range s.master {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func (s *Store) MatchingKeys(terms []string, partial bool, limit int) map[string]struct{} {
	clean := make([]string, 0, len(terms))
	for _, t := range terms {
		if t = strings.TrimSpace(t); t != "" {
			clean = append(clean, t)
		}
	}
	out := map[string]struct{}{}
	if len(clean) == 0 {
		return out
	}
	s.mu.RLock()
	keys := s.sortedKeysLocked()
	buckets := make(map[string][]string, len(keys))
	for _, key := range keys {
		buckets[key] = strings.Split(key, ":")
	}
	s.mu.RUnlock()
	add := func(key string) {
		if limit > 0 && len(out) >= limit {
			return
		}
		out[key] = struct{}{}
	}
	// Точные алиасы.
	for _, key := range keys {
		for _, part := range buckets[key] {
			for _, term := range clean {
				if part == term {
					add(key)
					goto nextExact
				}
			}
		}
	nextExact:
	}
	if !partial {
		return out
	}
	// Сначала префиксы, затем подстроки.
	for _, key := range keys {
		for _, term := range clean {
			matched := false
			for _, part := range buckets[key] {
				if strings.HasPrefix(part, term) {
					matched = true
					break
				}
			}
			if matched {
				add(key)
				break
			}
		}
	}
	for _, key := range keys {
		for _, term := range clean {
			if strings.Contains(key, term) {
				add(key)
				break
			}
		}
	}
	return out
}

func (s *Store) FastDB() map[string][]string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := map[string][]string{}
	seen := map[string]map[string]bool{}
	for key := range s.master {
		for _, part := range strings.Split(key, ":") {
			if part == "" {
				continue
			}
			if seen[part] == nil {
				seen[part] = map[string]bool{}
			}
			if seen[part][key] {
				continue
			}
			seen[part][key] = true
			out[part] = append(out[part], key)
		}
	}
	for _, keys := range out {
		sort.Strings(keys)
	}
	return out
}

func (s *Store) LastUpdateDB() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var max time.Time
	for _, v := range s.master {
		if v.UpdateTime.After(max) {
			max = v.UpdateTime
		}
	}
	if max.IsZero() {
		return "01.01.2000 01:01"
	}
	return max.UTC().Format("02.01.2006 15:04")
}

func (s *Store) RebuildIndexes() error { return nil }

func (s *Store) RemoveKeyFromMasterDb(key string) {
	s.mu.Lock()
	delete(s.master, key)
	s.mu.Unlock()
}

func (s *Store) Search(query, title, titleOriginal string, year, isSerial int) ([]storage.TorrentDetails, error) {
	return s.SearchContext(context.Background(), query, title, titleOriginal, year, isSerial)
}

func (s *Store) SearchContext(ctx context.Context, query, title, titleOriginal string, year, isSerial int) ([]storage.TorrentDetails, error) {
	return search.SearchWithContext(ctx, s, query, title, titleOriginal, year, isSerial)
}

func (s *Store) JackettSearch(p storage.SearchParams) (storage.JackettResult, error) {
	return s.JackettSearchContext(context.Background(), p)
}

func (s *Store) JackettSearchContext(ctx context.Context, p storage.SearchParams) (storage.JackettResult, error) {
	return search.JackettSearchWithContext(ctx, s, p)
}

func (s *Store) TorrentsSearch(p storage.TorrentsParams) ([]storage.TorrentDetails, error) {
	return s.TorrentsSearchContext(context.Background(), p)
}

func (s *Store) TorrentsSearchContext(ctx context.Context, p storage.TorrentsParams) ([]storage.TorrentDetails, error) {
	return search.TorrentsSearchWithContext(ctx, s, p)
}

func (s *Store) Qualitys(name, originalname, typ string, page, take int) (map[string]map[int]storage.QualityRowJSON, error) {
	return s.QualitysContext(context.Background(), name, originalname, typ, page, take)
}

func (s *Store) QualitysContext(ctx context.Context, name, originalname, typ string, page, take int) (map[string]map[int]storage.QualityRowJSON, error) {
	return search.QualitysWithContext(ctx, s, name, originalname, typ, page, take)
}

func (s *Store) QualitysFiltered(ctx context.Context, name, originalname, typ string, page, take int, filter search.BucketFilter) (map[string]map[int]storage.QualityRowJSON, error) {
	return search.QualitysWithContextFilter(ctx, s, name, originalname, typ, page, take, filter)
}

func magnetMatches(stored, target string) bool {
	stored = strings.TrimSpace(stored)
	target = strings.TrimSpace(target)
	if stored == "" || target == "" {
		return false
	}
	if strings.EqualFold(stored, target) {
		return true
	}
	th, ok := core.MagnetBTIH(target)
	if !ok {
		return false
	}
	sh, ok := core.MagnetBTIH(stored)
	return ok && sh == th
}

// FindByBTIH returns every posting carrying btih, in stable bucket/url order.
func (s *Store) FindByBTIH(ctx context.Context, btih [20]byte) ([]storage.TorrentDetails, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	entries := make([]string, 0, len(s.btihIndex[btih]))
	for entry := range s.btihIndex[btih] {
		entries = append(entries, entry)
	}
	sort.Strings(entries)
	type found struct {
		key string
		url string
		rec storage.TorrentDetails
	}
	results := make([]found, 0, len(entries))
	for _, entry := range entries {
		parts := strings.SplitN(entry, "\x00", 2)
		if len(parts) != 2 {
			continue
		}
		t, ok := s.buckets[parts[0]][parts[1]]
		if !ok {
			continue
		}
		rec := cloneRecord(t)
		sn, so := parts[0], ""
		if i := strings.IndexByte(sn, ':'); i >= 0 {
			sn, so = sn[:i], sn[i+1:]
		}
		if sn != "" {
			rec["_sn"] = sn
		}
		if so != "" {
			rec["_so"] = so
		}
		results = append(results, found{key: parts[0], url: parts[1], rec: rec})
	}
	s.mu.RUnlock()
	out := make([]storage.TorrentDetails, 0, len(results))
	for _, r := range results {
		out = append(out, r.rec)
	}
	return out, nil
}

// FindTorrentKeyByMagnet is the legacy bucket-key lookup kept for callers of
// the old interface; it shares FindByBTIH instead of scanning buckets.
func (s *Store) FindTorrentKeyByMagnet(magnet string) string {
	btih, ok := core.MagnetBTIH(magnet)
	if !ok {
		return ""
	}
	recs, err := s.FindByBTIH(context.Background(), btih)
	if err != nil || len(recs) == 0 {
		return ""
	}
	return storage.BucketKeyOf(recs[0])
}

func (s *Store) UpdateTorrentFfprobeInfo(torrentKey, magnet string, ffprobeTryingData int, ffprobe any, languages []string) error {
	if strings.TrimSpace(torrentKey) == "" || strings.TrimSpace(magnet) == "" {
		return fmt.Errorf("teststore: torrentKey and magnet are required")
	}
	mu := s.shard(torrentKey)
	mu.Lock()
	defer mu.Unlock()
	bucket, err := s.OpenReadOrEmpty(torrentKey)
	if err != nil {
		return fmt.Errorf("teststore: read bucket: %w", err)
	}
	found := false
	for url, t := range bucket {
		if !magnetMatches(asString(t["magnet"]), magnet) {
			continue
		}
		found = true
		t["ffprobe_tryingdata"] = ffprobeTryingData
		if ffprobe != nil {
			t["ffprobe"] = ffprobe
		}
		if languages != nil {
			uniq := map[string]struct{}{}
			out := make([]string, 0, len(languages))
			for _, l := range languages {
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
			if len(out) > 0 {
				t["languages"] = out
			} else {
				delete(t, "languages")
			}
		}
		t["updateTime"] = time.Now().UTC().Format(time.RFC3339Nano)
		bucket[url] = t
		break
	}
	if !found {
		return fmt.Errorf("teststore: torrent with magnet not found in key %s", torrentKey)
	}
	return s.saveLocked(torrentKey, bucket, time.Now().UTC())
}

func (s *Store) MigrateTorrentToNewKey(t storage.TorrentDetails, newKey string) error {
	if newKey == "" || !strings.Contains(newKey, ":") {
		return nil
	}
	url := strings.TrimSpace(asString(t["url"]))
	if url == "" {
		return nil
	}
	mu := s.shard(newKey)
	mu.Lock()
	defer mu.Unlock()
	bucket, err := s.OpenReadOrEmpty(newKey)
	if err != nil {
		return err
	}
	bucket[url] = t
	return s.saveLocked(newKey, bucket, time.Now().UTC())
}

func (s *Store) RunBackgroundJobs(ctx context.Context) {
	<-ctx.Done()
}

func (s *Store) FindCorrupt(sampleSize int) map[string]any {
	return map[string]any{"ok": true, "total": 0, "problems": map[string]any{}}
}

func (s *Store) FindDuplicateKeys(tracker string, excludeNumeric bool) map[string]any {
	return map[string]any{"ok": true, "duplicates": []any{}}
}

func (s *Store) FindEmptySearchFields(sampleSize int) map[string]any {
	return map[string]any{"ok": true, "sampled": 0, "empty": 0}
}

func (s *Store) RemoveNullValues() (int, int, error) { return 0, 0, nil }

func (s *Store) StatsByTracker(ctx context.Context, tracker string) (storage.TrackerStats, error) {
	tracker = strings.TrimSpace(tracker)
	out := storage.TrackerStats{Tracker: tracker, Keys: []string{}}
	if tracker == "" {
		return out, nil
	}
	for _, item := range s.OrderedMasterEntries() {
		if err := ctx.Err(); err != nil {
			return storage.TrackerStats{}, fmt.Errorf("teststore: stats by tracker: %w", err)
		}
		bucket, err := s.OpenRead(item.Key)
		if err != nil {
			continue
		}
		has := false
		for _, t := range bucket {
			if !strings.EqualFold(strings.TrimSpace(asString(t["trackerName"])), tracker) {
				continue
			}
			has = true
			out.Total++
			if strings.TrimSpace(asString(t["magnet"])) != "" {
				out.WithMagnet++
			}
		}
		if has && item.Key != "" {
			out.Keys = append(out.Keys, item.Key)
		}
	}
	out.WithoutMagnet = out.Total - out.WithMagnet
	out.KeysCount = len(out.Keys)
	return out, nil
}

func (s *Store) StorageStats(ctx context.Context) (storage.StorageStats, error) {
	if err := ctx.Err(); err != nil {
		return storage.StorageStats{}, fmt.Errorf("teststore: storage stats: %w", err)
	}
	s.mu.RLock()
	n := int64(len(s.master))
	s.mu.RUnlock()
	var bytes int64
	if n > 0 {
		bytes = 1
	}
	return storage.StorageStats{
		Backend:     "postgresql",
		Torrents:    n,
		Buckets:     n,
		Bytes:       bytes,
		CollectedAt: time.Now().UTC().Format(time.RFC3339),
	}, nil
}

func asString(v any) string { return convert.String(v) }
