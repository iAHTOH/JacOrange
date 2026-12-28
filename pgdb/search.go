package pgdb

import (
	"context"
	"strings"

	"jacorange/core"
	"jacorange/search"
	"jacorange/storage"
)

// The search algorithms (exact alias lookup, year/type matching, duplicate
// magnet merging, quality aggregation) live in search and work against any
// storage.BucketSource. Sharing them is deliberate: the JSON shape of
// /api/v1.0/torrents, the Jackett endpoint and the Torznab endpoints must not
// depend on which backend is configured.
//
// What the PostgreSQL backend adds is the last step: a bucket read returns one
// record per tracker url (that is what the parsers need), while a client must
// see one item per info-hash. finishSearch folds them and puts this node's own
// peer address into the magnet.
//
// All search algorithms are shared with the in-memory test store through
// storage.BucketSource, so the API response shape does not depend on where
// the rows are stored.

// Search is the title/year lookup behind the Lampa-facing endpoints.
func (db *DB) Search(query, title, titleOriginal string, year, isSerial int) ([]storage.TorrentDetails, error) {
	return db.SearchContext(context.Background(), query, title, titleOriginal, year, isSerial)
}

func (db *DB) SearchContext(ctx context.Context, query, title, titleOriginal string, year, isSerial int) ([]storage.TorrentDetails, error) {
	ctx, cancel := search.WithTimeout(ctx, db.GetConfig())
	defer cancel()
	items, err := search.SearchWithContext(ctx, db, query, title, titleOriginal, year, isSerial)
	if err != nil {
		return items, err
	}
	return db.finishSearch(items), nil
}

// JackettSearch serves /api/v2.0/indexers/*/results (and Torznab on top).
func (db *DB) JackettSearch(p storage.SearchParams) (storage.JackettResult, error) {
	return db.JackettSearchContext(context.Background(), p)
}

func (db *DB) JackettSearchContext(ctx context.Context, p storage.SearchParams) (storage.JackettResult, error) {
	ctx, cancel := search.WithTimeout(ctx, db.GetConfig())
	defer cancel()
	res, err := search.JackettSearchWithContext(ctx, db, p)
	if err != nil {
		return res, err
	}
	res.Results = db.finishSearch(res.Results)
	return res, nil
}

// TorrentsSearch serves the /api/v1.0/torrents listing.
func (db *DB) TorrentsSearch(p storage.TorrentsParams) ([]storage.TorrentDetails, error) {
	return db.TorrentsSearchContext(context.Background(), p)
}

func (db *DB) TorrentsSearchContext(ctx context.Context, p storage.TorrentsParams) ([]storage.TorrentDetails, error) {
	ctx, cancel := search.WithTimeout(ctx, db.GetConfig())
	defer cancel()
	items, err := search.TorrentsSearchWithContext(ctx, db, p)
	if err != nil {
		return items, err
	}
	return db.finishSearch(items), nil
}

// Qualitys feeds the per-title quality table (the Lampa detail page).
func (db *DB) Qualitys(name, originalname, typ string, page, take int) (map[string]map[int]storage.QualityRowJSON, error) {
	return db.QualitysContext(context.Background(), name, originalname, typ, page, take)
}

func (db *DB) QualitysContext(ctx context.Context, name, originalname, typ string, page, take int) (map[string]map[int]storage.QualityRowJSON, error) {
	ctx, cancel := search.WithTimeout(ctx, db.GetConfig())
	defer cancel()
	return search.QualitysWithContext(ctx, db, name, originalname, typ, page, take)
}

// QualitysFiltered is QualitysContext with a caller-supplied bucket filter
// (used by the server's dead-torrent filter).
func (db *DB) QualitysFiltered(ctx context.Context, name, originalname, typ string, page, take int, filter search.BucketFilter) (map[string]map[int]storage.QualityRowJSON, error) {
	ctx, cancel := search.WithTimeout(ctx, db.GetConfig())
	defer cancel()
	return search.QualitysWithContextFilter(ctx, db, name, originalname, typ, page, take, filter)
}

// finishSearch turns the per-tracker records a search produced into the items
// the client sees.
//
// Folding duplicates is not optional here, it is what the schema means: a row
// is one tracker's posting, so a release two trackers carry is two rows and a
// search over them yields two records — every one of them with the same
// info-hash, the same magnet and the same client-visible item. The merge is the shared
// search one, so the joined tracker names, the united announce list and the
// seeder count come out identically on every storage implementation.
//
// The magnet is then rebuilt from scratch out of two things: the torrent's
// announce list with account credentials stripped (a private tracker mints its
// URL per account; it must not reach a client or a federation peer), and this
// node's own peer address as x.pe=<ip:port> — that hint is what lets the
// client's torrent engine reach the DHT cache of internal/p2p when every
// tracker in the list is blocked or dead. The hint is only added when the
// operator configured an address peers can actually reach.
func (db *DB) finishSearch(items []storage.TorrentDetails) []storage.TorrentDetails {
	if len(items) == 0 {
		return items
	}
	items = search.MergeDuplicateMagnets(items)
	peers := db.peerPoints()
	for _, item := range items {
		magnet := strings.TrimSpace(asString(item["magnet"]))
		hexHash, name, fromMagnet := core.ParseMagnet(magnet)
		if hexHash == "" {
			continue
		}
		trackers := core.CleanAnnounceList(asStringSlice(item["trackers"]))
		// Announces the merged magnet knows about but the stored list does not
		// (an older row, a record whose magnet carried its own trackers) are
		// kept as well — the point is that the client sees every tracker.
		trackers = core.CleanAnnounceList(append(trackers, fromMagnet...))
		// Старые записи NNM-Club могли сохранить «голый» magnet без tr=
		// (portal-страница отдаёт только xt). Добавляем штатные трекеры
		// трекера, чтобы TorrServer и dead-фильтр могли с ними работать.
		trackers = core.CleanAnnounceList(append(trackers,
			core.FallbackAnnouncesForTrackers(asString(item["trackerName"]))...))
		// Even when the record carries announce URLs of its own tracker, those
		// may be private-passkey URLs stripped of credentials (NNMClub) or
		// passkey-protected without any public tracker (Kinozal). Appending
		// open trackers gives TorrServer a working way to fetch metadata.
		trackers = core.CleanAnnounceList(append(trackers, core.PublicFallbackAnnounces()...))
		if built := core.BuildMagnet(hexHash, name, trackers, peers); built != "" {
			item["magnet"] = built
		}
	}
	return items
}
