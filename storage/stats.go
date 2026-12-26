package storage

import "context"

// StorageStats is the database card of the stats page: how much is stored and
// how much room it takes, answered by PostgreSQL from its own catalogues
// (pg_database_size, per-table sizes, per-tracker counts).
type StorageStats struct {
	Backend  string `json:"backend"`            // "postgresql" | "files"
	Version  string `json:"version,omitempty"`  // backend version, postgres only
	Database string `json:"database,omitempty"` // database name, postgres only

	Torrents int64 `json:"torrents"`          // unique releases (infohashes)
	Sources  int64 `json:"sources,omitempty"` // tracker rows, one per release and tracker
	Buckets  int64 `json:"buckets,omitempty"` // bucket files, file store only

	Bytes      int64 `json:"bytes"`                // everything the store occupies on disk
	TableBytes int64 `json:"tableBytes,omitempty"` // heap only
	IndexBytes int64 `json:"indexBytes,omitempty"` // indexes only

	Tables   []StorageTable   `json:"tables,omitempty"`
	Trackers []StorageTracker `json:"trackers,omitempty"`

	Newest string `json:"newest,omitempty"` // freshest record
	Oldest string `json:"oldest,omitempty"`
	// Warnings lists non-fatal backend degradations (for example a missing
	// pg_trgm extension or a GIN index that could not be created).
	Warnings    []string `json:"warnings,omitempty"`
	CollectedAt string   `json:"collectedAt"`
}

// StorageTable is one relation of the store: how many rows and how much room,
// with the index share broken out because a trigram index is usually the
// bigger half of a search table.
type StorageTable struct {
	Name       string `json:"name"`
	Rows       int64  `json:"rows"`
	Bytes      int64  `json:"bytes"`
	TableBytes int64  `json:"tableBytes"`
	IndexBytes int64  `json:"indexBytes"`
}

// StorageTracker is how many releases one tracker contributed.
type StorageTracker struct {
	Tracker  string `json:"tracker"`
	Torrents int64  `json:"torrents"`
}

// StatsSource is implemented by the stores that can report their own size. It
// is deliberately not part of Store: a backend that cannot count itself
// simply does not implement it, and the endpoint then answers with the backend
// name alone.
type StatsSource interface {
	StorageStats(ctx context.Context) (StorageStats, error)
}
