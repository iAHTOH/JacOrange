// Package p2p is jacorange's own participant in the BitTorrent network: a DHT
// node, a ut_metadata spider that turns info-hashes into searchable records,
// and a BEP 44 federation that exchanges those records with other jacorange
// nodes.
//
// It is only available on the PostgreSQL backend: a torrent nobody
// ever indexed on a tracker has no bucket to live in, so the record model here
// is what pgdb stores and what the search API reads back.
package p2p

import (
	"context"
	"time"

	"jacorange/storage"
)

// Origin says where a record came from. A tracker record outranks anything
// the network produced: the tracker's page carries the title in a human form,
// the DHT metadata carries only the file names.
type Origin string

const (
	OriginTracker Origin = "tracker"    // a parser saw it on a tracker
	OriginSpider  Origin = "dht_spider" // this node fetched the metadata over ut_metadata
	OriginBundle  Origin = "bep44"      // a federation bundle announced the hash
	OriginDHT     Origin = "dht"        // hear-say only: an infohash, nothing more
)

// rank orders origins so a merge keeps the most informative one.
func (o Origin) rank() int {
	switch o {
	case OriginTracker:
		return 3
	case OriginSpider:
		return 2
	case OriginBundle:
		return 1
	default:
		return 0
	}
}

// Rank is exposed for the SQL layer, which stores the winner of a merge.
func (o Origin) Rank() int { return o.rank() }

// BetterOrigin returns whichever of the two origins carries more information.
func BetterOrigin(a, b Origin) Origin {
	if a.rank() >= b.rank() {
		return a
	}
	return b
}

// FileEntry is one file of a multi-file torrent, as stored in `torrents.files`.
type FileEntry struct {
	Path   string `json:"path"`
	Length int64  `json:"length"`
}

// Peer is a federation member: its ed25519 public key, the address it
// announced and the sequence number of its last seen bundle. A peer record is
// itself published on the DHT (BEP 44 mutable item), so valid_until is what
// keeps dead nodes from accumulating.
type Peer struct {
	PublicKey  [32]byte
	Addr       string
	Name       string
	Seq        int64
	LastSeen   time.Time
	ValidUntil time.Time
	Active     bool
	// TrustLevel is what the operator granted: 1 accepts only records that
	// came with a tracker (an announce list is what makes a record verifiable),
	// 2 accepts everything the peer publishes. Level 0 or unknown is treated
	// as 1 — a peer's signature proves authorship, not quality.
	TrustLevel int
}

// Record is one torrent as the P2P subsystem knows it. Everything the search API
// needs is a field; the leftovers a parser produced (the tracker's topic id,
// its download id, the raw date string) travel in RawMeta.
type Record struct {
	Btih           [20]byte
	Title          string
	Name           string
	OriginalName   string
	SearchName     string
	SearchOrigName string
	ReleaseYear    int
	SizeBytes      int64
	SizeName       string
	Quality        int
	VideoType      string
	Voices         []string
	Languages      []string
	Types          []string
	Seasons        []int
	Files          []FileEntry
	Trackers       []string
	Seeders        int
	Leechers       int
	IsPrivate      bool
	Magnet         string
	Origin         Origin
	KpID           string
	ImdbID         string
	RawMeta        map[string]any

	SeqID     int64
	CreatedAt time.Time
	UpdatedAt time.Time
}

// UpsertResult is what a batch write did, per record.
type UpsertResult struct {
	Inserted  int
	Updated   int
	Unchanged int
}

// Store is the persistence the engine needs. pgdb implements it; the tests
// substitute a map.
type Store interface {
	// UpsertRecords merges records into the store keyed by info-hash. A record
	// that already exists keeps its tracker data and gains what the incoming
	// one knows.
	UpsertRecords(recs []Record) (UpsertResult, error)
	// InfoHashes streams every info-hash the store holds. The engine keeps the
	// whole set in RAM to filter DHT traffic without touching the database on
	// each incoming hash; a callback avoids a second materialised copy.
	InfoHashes(fn func(hash [20]byte, private bool) error) error
	// KnownInfoHashes answers, for each hash, whether the store already has it.
	// It is the spider's admission filter: querying the DHT for a hash the
	// index already holds is wasted work.
	KnownInfoHashes(hashes [][20]byte) ([]bool, error)
	// FindByBTIH returns stored postings for one info-hash. The spider uses it
	// to re-check the live index before spending a metadata roundtrip on a
	// hash that tracker parsers wrote after startup.
	FindByBTIH(ctx context.Context, btih [20]byte) ([]storage.TorrentDetails, error)
	// InfoHashCount is the size of the index, for /stats.
	InfoHashCount() (int64, error)
	// FreshInfoHashes returns up to limit public info-hashes, most recently
	// updated first. The peer cache walks it to announce what users actually
	// search for, so a get_peers from a client can be answered with real peers.
	FreshInfoHashes(limit int) ([][20]byte, error)
	// Delta returns the records that changed after a publication cursor,
	// ordered by SeqID. It is what the federation publishes.
	Delta(afterSeq int64, limit int) ([]Record, error)
	// Peers returns the federation peers that are still valid.
	Peers(limit int) ([]Peer, error)
	// UpsertPeer stores a peer record signed by its own key.
	UpsertPeer(p Peer) error
	// DeletePeer drops a peer (its record expired or was revoked).
	DeletePeer(publicKey []byte) error
}
