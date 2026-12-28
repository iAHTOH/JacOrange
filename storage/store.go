package storage

import (
	"context"
	"time"

	"jacorange/app"
)

// Store — общий контракт хранилища для HTTP-обработчиков, парсеров,
// фоновых задач и анализатора tracks. Его реализует PostgreSQL-бэкенд
// pgdb (и in-memory teststore для тестов).
type Store interface {
	// --- configuration ---
	GetConfig() app.Config
	SetConfig(cfg app.Config)
	// DataDirPath is the Data directory for auxiliary files (parser tasks,
	// logs, tracks).
	DataDirPath() string

	// --- buckets ---
	// KeyDb builds the bucket key (also the dedup grouping) for a title.
	KeyDb(name, original string) string
	OpenRead(key string) (map[string]TorrentDetails, error)
	// OpenReadMany loads several buckets in one round trip. Keys with no rows
	// are omitted; the caller treats a missing key as an empty bucket.
	OpenReadMany(ctx context.Context, keys []string) (map[string]map[string]TorrentDetails, error)
	OpenReadOrEmpty(key string) (map[string]TorrentDetails, error)
	OpenReadNoCache(key string) (map[string]TorrentDetails, error)
	OpenReadOrEmptyLocked(key string) (map[string]TorrentDetails, func(), error)
	SaveBucket(key string, bucket map[string]TorrentDetails, updatedAt time.Time) error
	SaveBucketUnlocked(key string, bucket map[string]TorrentDetails, updatedAt time.Time) error

	// --- index ---
	MasterEntries() map[string]TorrentInfo
	UnorderedMasterEntries() []MasterEntry
	OrderedMasterEntries() []MasterEntry
	MatchingKeys(terms []string, partial bool, limit int) map[string]struct{}
	FastDB() map[string][]string
	LastUpdateDB() string
	RebuildIndexes() error
	RemoveKeyFromMasterDb(key string)

	// --- search ---
	Search(query, title, titleOriginal string, year, isSerial int) ([]TorrentDetails, error)
	JackettSearch(p SearchParams) (JackettResult, error)
	TorrentsSearch(p TorrentsParams) ([]TorrentDetails, error)
	Qualitys(name, originalname, typ string, page, take int) (map[string]map[int]QualityRowJSON, error)
	// FindByBTIH returns every stored posting carrying the given info-hash.
	// PostgreSQL answers it with an index lookup on torrents.btih; the
	// in-memory test store uses the same contract without bucket scans.
	FindByBTIH(ctx context.Context, btih [20]byte) ([]TorrentDetails, error)
	// UpdateTorrentFfprobeInfo stores the analyzer's ffprobe verdict on a record.
	UpdateTorrentFfprobeInfo(torrentKey, magnet string, ffprobeTryingData int, ffprobe any, languages []string) error

	// --- lifecycle / maintenance ---
	RunBackgroundJobs(ctx context.Context)
	MigrateTorrentToNewKey(t TorrentDetails, newKey string) error
	FindCorrupt(sampleSize int) map[string]any
	FindDuplicateKeys(tracker string, excludeNumeric bool) map[string]any
	FindEmptySearchFields(sampleSize int) map[string]any
	RemoveNullValues() (int, int, error)

	// --- statistics ---
	StatsByTracker(ctx context.Context, tracker string) (TrackerStats, error)

	// --- quotas ---
	LoadQuota(ctx context.Context, tracker string) (QuotaState, error)
	ReserveQuota(ctx context.Context, tracker, owner, day string, now time.Time) (QuotaReservation, error)
	RefundQuota(ctx context.Context, tracker, owner, day string) error
	RecordQuotaLimit(ctx context.Context, tracker string, limit int, exact bool) error
	BlockQuota(ctx context.Context, tracker string, until time.Time, reason string) error
}

// BucketSource — минимальная поверхность чтения, которой достаточно общим
// алгоритмам поиска (SearchWith, JackettSearchWith, TorrentsSearchWith,
// QualitysWith). Ей удовлетворяет любой Store.
type BucketSource interface {
	GetConfig() app.Config
	OpenRead(key string) (map[string]TorrentDetails, error)
	OpenReadMany(ctx context.Context, keys []string) (map[string]map[string]TorrentDetails, error)
	MasterEntries() map[string]TorrentInfo
	// MatchingKeys returns the bucket keys whose alias (a ":"-separated part of
	// the key, i.e. SearchName(name) / SearchName(originalname)) matches one of
	// terms. Exact alias matches always come first; when partial is true the
	// result is extended with prefix, then substring matches, bounded by limit
	// (0 = unbounded).
	MatchingKeys(terms []string, partial bool, limit int) map[string]struct{}
}

// Контрактный Store обязан подходить всюду, где поиску нужен BucketSource.
var (
	_ BucketSource = (Store)(nil)
	_ QuotaStore   = (Store)(nil)
)
