package filedb

import (
	"jacorange/search"
	"jacorange/storage"
)

// MasterEntries returns a copy of the bucket index.
func (db *DB) MasterEntries() map[string]TorrentInfo {
	db.mu.RLock()
	defer db.mu.RUnlock()
	out := make(map[string]TorrentInfo, len(db.masterDb))
	for k, v := range db.masterDb {
		out[k] = v
	}
	return out
}

func (db *DB) JackettSearch(p SearchParams) (JackettResult, error) {
	return search.JackettSearchWith(db, p)
}

func (db *DB) TorrentsSearch(p TorrentsParams) ([]TorrentDetails, error) {
	return search.TorrentsSearchWith(db, p)
}

func (db *DB) Qualitys(name, originalname, typ string, page, take int) (map[string]map[int]QualityRowJSON, error) {
	return search.QualitysWith(db, name, originalname, typ, page, take)
}

// SearchWith — совместимая обёртка над search.SearchWith.
func SearchWith(src storage.BucketSource, query, title, titleOriginal string, year, isSerial int) ([]TorrentDetails, error) {
	return search.SearchWith(src, query, title, titleOriginal, year, isSerial)
}

// JackettSearchWith — совместимая обёртка над search.JackettSearchWith.
func JackettSearchWith(src storage.BucketSource, p SearchParams) (JackettResult, error) {
	return search.JackettSearchWith(src, p)
}

// TorrentsSearchWith — совместимая обёртка над search.TorrentsSearchWith.
func TorrentsSearchWith(src storage.BucketSource, p TorrentsParams) ([]TorrentDetails, error) {
	return search.TorrentsSearchWith(src, p)
}

// QualitysWith — совместимая обёртка над search.QualitysWith.
func QualitysWith(src storage.BucketSource, name, originalname, typ string, page, take int) (map[string]map[int]QualityRowJSON, error) {
	return search.QualitysWith(src, name, originalname, typ, page, take)
}

// RowsRelevant — совместимая обёртка над search.RowsRelevant.
func RowsRelevant(rows []TorrentDetails, year int, queries ...string) bool {
	return search.RowsRelevant(rows, year, queries...)
}

// MergeDuplicateMagnets — совместимая обёртка над search.MergeDuplicateMagnets.
func MergeDuplicateMagnets(items []TorrentDetails) []TorrentDetails {
	return search.MergeDuplicateMagnets(items)
}
