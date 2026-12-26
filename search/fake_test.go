package search

import (
	"context"
	"os"
	"strings"

	"jacorange/app"
	"jacorange/storage"
)

// fakeSource — минимальный BucketSource для unit-тестов поиска: держит
// готовые bucket-ы в памяти и честно реализует поиск ключей по алиасам.
type fakeSource struct {
	cfg        app.Config
	buckets    map[string]map[string]storage.TorrentDetails
	master     map[string]storage.TorrentInfo
	reads      map[string]int
	batchCalls int
}

func newFakeSource(cfg app.Config) *fakeSource {
	return &fakeSource{
		cfg:     cfg,
		buckets: map[string]map[string]storage.TorrentDetails{},
		master:  map[string]storage.TorrentInfo{},
		reads:   map[string]int{},
	}
}

func (f *fakeSource) add(key string, info storage.TorrentInfo, bucket map[string]storage.TorrentDetails) {
	f.buckets[key] = bucket
	f.master[key] = info
}

func (f *fakeSource) GetConfig() app.Config { return f.cfg }

func (f *fakeSource) OpenRead(key string) (map[string]storage.TorrentDetails, error) {
	f.reads[key]++
	b, ok := f.buckets[key]
	if !ok {
		return nil, os.ErrNotExist
	}
	return b, nil
}

func (f *fakeSource) OpenReadMany(ctx context.Context, keys []string) (map[string]map[string]storage.TorrentDetails, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.batchCalls++
	out := map[string]map[string]storage.TorrentDetails{}
	for _, key := range keys {
		f.reads[key]++
		if b, ok := f.buckets[key]; ok {
			out[key] = b
		}
	}
	return out, nil
}

func (f *fakeSource) MasterEntries() map[string]storage.TorrentInfo {
	out := make(map[string]storage.TorrentInfo, len(f.master))
	for k, v := range f.master {
		out[k] = v
	}
	return out
}

func (f *fakeSource) MatchingKeys(terms []string, partial bool, limit int) map[string]struct{} {
	out := map[string]struct{}{}
	add := func(key string) {
		if limit > 0 && len(out) >= limit {
			return
		}
		out[key] = struct{}{}
	}
	for _, key := range sortedMasterKeys(f.master) {
		parts := strings.Split(key, ":")
		exact := false
		for _, term := range terms {
			if term == "" {
				continue
			}
			for _, p := range parts {
				if p == term {
					exact = true
				}
			}
		}
		if exact {
			add(key)
			continue
		}
		if !partial {
			continue
		}
		for _, term := range terms {
			if term != "" && strings.Contains(key, term) {
				add(key)
				break
			}
		}
	}
	return out
}

func sortedMasterKeys(m map[string]storage.TorrentInfo) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}
