package pgdb

import (
	"jacred/filedb"
)

// The search algorithms (exact alias lookup, year/type matching, duplicate
// magnet merging, quality aggregation) live in filedb and work against any
// filedb.BucketSource. Sharing them is deliberate: the JSON shape of
// /api/v1.0/torrents, the Jackett endpoint and the Torznab endpoints must not
// depend on which backend is configured.

// Search is the title/year lookup behind the Lampa-facing endpoints.
func (db *DB) Search(query, title, titleOriginal string, year, isSerial int) ([]filedb.TorrentDetails, error) {
	return filedb.SearchWith(db, query, title, titleOriginal, year, isSerial)
}

// JackettSearch serves /api/v2.0/indexers/*/results (and Torznab on top).
func (db *DB) JackettSearch(p filedb.SearchParams) (filedb.JackettResult, error) {
	return filedb.JackettSearchWith(db, p)
}

// TorrentsSearch serves the /api/v1.0/torrents listing.
func (db *DB) TorrentsSearch(p filedb.TorrentsParams) ([]filedb.TorrentDetails, error) {
	return filedb.TorrentsSearchWith(db, p)
}

// Qualitys feeds the per-title quality table (the Lampa detail page).
func (db *DB) Qualitys(name, originalname, typ string, page, take int) (map[string]map[int]filedb.QualityRowJSON, error) {
	return filedb.QualitysWith(db, name, originalname, typ, page, take)
}
