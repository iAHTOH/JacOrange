package filedb

import (
	"time"

	"jacorange/storage"
)

// Алиасы на общие типы и функции пакета storage. Старый код продолжает
// работать без изменений, пока не переведён на storage/search напрямую.
type (
	TorrentDetails = storage.TorrentDetails
	TorrentRecord  = storage.TorrentRecord
	TorrentInfo    = storage.TorrentInfo
	MasterEntry    = storage.MasterEntry
	SearchParams   = storage.SearchParams
	TorrentsParams = storage.TorrentsParams
	QualityRowJSON = storage.QualityRowJSON
	JackettResult  = storage.JackettResult
	MergeResult    = storage.MergeResult
	FFStreamLite   = storage.FFStreamLite
	StorageStats   = storage.StorageStats
	StorageTable   = storage.StorageTable
	StorageTracker = storage.StorageTracker
	TrackerStats   = storage.TrackerStats
	StatsSource    = storage.StatsSource
	BucketSource   = storage.BucketSource
)

func MergeTorrent(existing, incoming TorrentDetails, tracksAttempt int) MergeResult {
	return storage.MergeTorrent(existing, incoming, tracksAttempt)
}

func UpdateFullDetails(t TorrentDetails) {
	storage.UpdateFullDetails(t)
}

func SetFFProbeLookup(fn func(magnet string, types []string) []FFStreamLite) {
	storage.SetFFProbeLookup(fn)
}

func GetTorrentIDFromURL(trackerName, url string) int {
	return storage.GetTorrentIDFromURL(trackerName, url)
}

func FindByTrackerID(bucket map[string]TorrentDetails, trackerName, newURL string) (string, bool) {
	return storage.FindByTrackerID(bucket, trackerName, newURL)
}

func TorrentTime(t TorrentDetails, key string) time.Time {
	return storage.TorrentTime(t, key)
}

func ParseTime(v string) (time.Time, bool) {
	return storage.ParseTime(v)
}

func ToFileTimeUTC(t time.Time) int64 {
	return storage.ToFileTimeUTC(t)
}

func NormalizeFileTime(ft int64) int64 {
	return storage.NormalizeFileTime(ft)
}

func SyncFileTime(ft int64) int64 {
	return storage.SyncFileTime(ft)
}
