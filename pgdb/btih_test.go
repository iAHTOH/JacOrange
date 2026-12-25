package pgdb

import (
	"context"
	"strings"
	"testing"
	"time"

	"jacorange/filedb"
	"jacorange/internal/p2p"
)

// Two trackers, two topic urls, one info-hash: that is one torrent with two
// sources — the dedup the btih key exists for.
func TestPGDBDuplicateAcrossTrackers(t *testing.T) {
	db := newTestDB(t)
	key := "матрица:matrix"
	const btih = "0123456789ABCDEF0123456789ABCDEF01234567"
	now := time.Now().UTC().Format(time.RFC3339Nano)
	bucket := map[string]filedb.TorrentDetails{
		"https://rutracker.example/1": {
			"trackerName":  "rutracker",
			"url":          "https://rutracker.example/1",
			"title":        "Матрица (1999) BDRip 1080p",
			"name":         "Матрица",
			"originalname": "The Matrix",
			"relased":      1999,
			"sizeName":     "7.45 GB",
			"createTime":   now,
			"updateTime":   now,
			"sid":          100,
			"pir":          10,
			"magnet":       "magnet:?xt=urn:btih:" + btih + "&tr=udp%3A%2F%2Ftr.rutracker.example%3A80",
			"types":        []string{"movie"},
			"_sn":          "матрица",
			"_so":          "matrix",
		},
		"https://kinozal.example/2": {
			"trackerName":  "kinozal",
			"url":          "https://kinozal.example/2",
			"title":        "Матрица (1999) BDRip 1080p",
			"name":         "Матрица",
			"originalname": "The Matrix",
			"relased":      1999,
			"sizeName":     "7.45 GB",
			"createTime":   now,
			"updateTime":   now,
			"sid":          250,
			"pir":          40,
			"magnet":       "magnet:?xt=urn:btih:" + btih + "&tr=udp%3A%2F%2Ftr.kinozal.example%3A80",
			"types":        []string{"movie"},
			"_sn":          "матрица",
			"_so":          "matrix",
		},
	}
	if err := db.SaveBucket(key, bucket, time.Now().UTC()); err != nil {
		t.Fatalf("SaveBucket: %v", err)
	}

	var torrents, sources int
	if err := db.pool.QueryRow(context.Background(), `SELECT count(*) FROM jacorange_torrents`).Scan(&torrents); err != nil {
		t.Fatalf("count torrents: %v", err)
	}
	if err := db.pool.QueryRow(context.Background(), `SELECT count(*) FROM jacorange_torrent_sources`).Scan(&sources); err != nil {
		t.Fatalf("count sources: %v", err)
	}
	if torrents != 1 || sources != 2 {
		t.Fatalf("torrents=%d sources=%d, want 1 and 2", torrents, sources)
	}

	// The parser contract: one record per topic url, so a parser finds its own
	// url in the bucket and sees its own seeder count.
	got, err := db.OpenRead(key)
	if err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("bucket entries = %d, want 2", len(got))
	}
	if v, _ := got["https://kinozal.example/2"]["sid"].(int); v != 250 {
		t.Fatalf("kinozal sid = %#v", got["https://kinozal.example/2"]["sid"])
	}
	if got["https://rutracker.example/1"]["trackerName"] != "rutracker" {
		t.Fatalf("rutracker entry = %#v", got["https://rutracker.example/1"])
	}

	// And the client contract: one item per info-hash, with every tracker name
	// and every announce URL this node has collected.
	items, err := db.Search("", "Матрица", "", 1999, 0)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("search results = %d, want 1", len(items))
	}
	magnet, _ := items[0]["magnet"].(string)
	for _, want := range []string{"tr.rutracker.example", "tr.kinozal.example"} {
		if !strings.Contains(magnet, want) {
			t.Fatalf("magnet %q misses announce %q", magnet, want)
		}
	}
	names, _ := items[0]["trackerName"].(string)
	if !strings.Contains(names, "rutracker") || !strings.Contains(names, "kinozal") {
		t.Fatalf("trackerName = %q", names)
	}
	if v, _ := items[0]["sid"].(int); v != 250 {
		t.Fatalf("merged sid = %v, want the highest seeder count", items[0]["sid"])
	}

	// With an external address configured the magnet also carries the peer
	// hint a client needs to reach this node's DHT cache.
	cfg := db.GetConfig()
	cfg.P2P.ExternalAddr = "203.0.113.7:6881"
	db.SetConfig(cfg)
	items, err = db.Search("", "Матрица", "", 1999, 0)
	if err != nil {
		t.Fatalf("Search with peer hint: %v", err)
	}
	magnet, _ = items[0]["magnet"].(string)
	if !strings.Contains(magnet, "x.pe=203.0.113.7") {
		t.Fatalf("magnet %q carries no peer hint", magnet)
	}
}

// A re-parse that produces the same data must not look like an update: the
// publication cursor (seq_id) and updated_at stay put, so the federation has
// nothing to republish and the parse counters stay quiet.
func TestPGDBResaveKeepsCursor(t *testing.T) {
	db := newTestDB(t)
	key, bucket := sampleTorrents()
	if err := db.SaveBucket(key, bucket, time.Now().UTC()); err != nil {
		t.Fatalf("SaveBucket: %v", err)
	}
	var seq1 int64
	var updated1 time.Time
	if err := db.pool.QueryRow(context.Background(),
		`SELECT seq_id, updated_at FROM jacorange_torrents`).Scan(&seq1, &updated1); err != nil {
		t.Fatalf("read cursor: %v", err)
	}
	time.Sleep(20 * time.Millisecond)
	if err := db.SaveBucket(key, bucket, time.Now().UTC()); err != nil {
		t.Fatalf("SaveBucket again: %v", err)
	}
	var seq2 int64
	var updated2 time.Time
	if err := db.pool.QueryRow(context.Background(),
		`SELECT seq_id, updated_at FROM jacorange_torrents`).Scan(&seq2, &updated2); err != nil {
		t.Fatalf("read cursor: %v", err)
	}
	if seq2 != seq1 {
		t.Fatalf("seq_id moved on an identical save: %d → %d", seq1, seq2)
	}
	if !updated2.Equal(updated1) {
		t.Fatalf("updated_at moved on an identical save: %s → %s", updated1, updated2)
	}
	delta, err := db.Delta(seq1, 10)
	if err != nil {
		t.Fatalf("Delta: %v", err)
	}
	if len(delta) != 0 {
		t.Fatalf("delta after an identical save = %d records, want 0", len(delta))
	}

	// A seeder refresh is stored but is not an update: "250 instead of 100" is
	// not worth a federation round trip.
	bucket["https://tracker.example/1"]["sid"] = 250
	if err := db.SaveBucket(key, bucket, time.Now().UTC()); err != nil {
		t.Fatalf("SaveBucket with fresh seeders: %v", err)
	}
	var seq3 int64
	if err := db.pool.QueryRow(context.Background(), `SELECT seq_id FROM jacorange_torrents`).Scan(&seq3); err != nil {
		t.Fatalf("read cursor: %v", err)
	}
	if seq3 != seq1 {
		t.Fatalf("a seeder refresh moved seq_id: %d → %d", seq1, seq3)
	}
	got, err := db.OpenRead(key)
	if err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	if v, _ := got["https://tracker.example/1"]["sid"].(int); v != 250 {
		t.Fatalf("seeders were not stored: %#v", got["https://tracker.example/1"]["sid"])
	}
}

// A parser re-parsing its own bucket must not reset the tracks analyzer's
// verdict — the analyzer is the only writer of ffprobe, and an announce list
// that gained a URL looks to MergeTorrent like a changed magnet.
func TestPGDBResaveKeepsFfprobe(t *testing.T) {
	db := newTestDB(t)
	key, bucket := sampleTorrents()
	if err := db.SaveBucket(key, bucket, time.Now().UTC()); err != nil {
		t.Fatalf("SaveBucket: %v", err)
	}
	rec := bucket["https://tracker.example/1"]
	magnet, _ := rec["magnet"].(string)
	if err := db.UpdateTorrentFfprobeInfo(key, magnet, 1, map[string]any{"codec": "h264"}, []string{"russian"}); err != nil {
		t.Fatalf("UpdateTorrentFfprobeInfo: %v", err)
	}
	// The parser comes back with its old record (no ffprobe fields at all).
	fresh := map[string]filedb.TorrentDetails{}
	for k, v := range bucket {
		cp := filedb.TorrentDetails{}
		for f, val := range v {
			cp[f] = val
		}
		delete(cp, "ffprobe")
		delete(cp, "ffprobe_tryingdata")
		fresh[k] = cp
	}
	if err := db.SaveBucket(key, fresh, time.Now().UTC()); err != nil {
		t.Fatalf("SaveBucket after probe: %v", err)
	}
	got, err := db.OpenRead(key)
	if err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	entry := got["https://tracker.example/1"]
	if _, ok := entry["ffprobe"].(map[string]any); !ok {
		t.Fatalf("ffprobe was reset by the parser: %#v", entry["ffprobe"])
	}
	langs, _ := entry["languages"].([]string)
	if !containsStr(langs, "russian") {
		t.Fatalf("the analyzer's language was lost: %#v", langs)
	}
}

// The p2p side: the spider asks which hashes are already indexed, the
// federation publishes what changed since its cursor, and a record the DHT
// produced merges under — never over — the tracker's data.
func TestPGDBP2PStore(t *testing.T) {
	db := newTestDB(t)
	key, bucket := sampleTorrents()
	if err := db.SaveBucket(key, bucket, time.Now().UTC()); err != nil {
		t.Fatalf("SaveBucket: %v", err)
	}
	var trackerRec p2p.Record
	rows, err := db.Delta(0, 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("Delta = %v, %v", rows, err)
	}
	trackerRec = rows[0]
	if trackerRec.Btih == ([20]byte{}) {
		t.Fatal("empty info-hash in delta")
	}

	// The spider reports the same hash with less information: a file name where
	// the tracker had a title, and the file list the tracker never had.
	spider := p2p.Record{
		Btih:         trackerRec.Btih,
		Title:        "Matrix.1999.BDRip.1080p.mkv",
		Name:         "matrix 1999 bdrip 1080p mkv",
		OriginalName: "The Matrix",
		Files:        []p2p.FileEntry{{Path: "Matrix.mkv", Length: 8000}},
		Origin:       p2p.OriginSpider,
	}
	res, err := db.UpsertRecords([]p2p.Record{spider})
	if err != nil {
		t.Fatalf("UpsertRecords: %v", err)
	}
	if res.Updated != 1 || res.Inserted != 0 {
		t.Fatalf("upsert result = %#v, want one update (files are new)", res)
	}
	after, err := db.Delta(0, 10)
	if err != nil || len(after) != 1 {
		t.Fatalf("Delta after spider = %v, %v", after, err)
	}
	if after[0].Title != trackerRec.Title || after[0].Name != trackerRec.Name {
		t.Fatalf("spider overwrote the tracker's title: %#v", after[0])
	}
	if after[0].Origin != p2p.OriginTracker {
		t.Fatalf("origin = %q, want the tracker to stay the better source", after[0].Origin)
	}
	if len(after[0].Files) != 1 || after[0].Files[0].Path != "Matrix.mkv" {
		t.Fatalf("files were not enriched: %#v", after[0].Files)
	}
	if after[0].SeqID <= trackerRec.SeqID {
		t.Fatalf("seq_id did not move on a real change: %d → %d", trackerRec.SeqID, after[0].SeqID)
	}

	// The same spider record again changes nothing.
	if res, err = db.UpsertRecords([]p2p.Record{spider}); err != nil {
		t.Fatalf("UpsertRecords twice: %v", err)
	}
	if res.Unchanged != 1 {
		t.Fatalf("second upsert = %#v, want unchanged", res)
	}

	// A hash the store has never seen is inserted with its own source of truth.
	fresh := p2p.Record{
		Btih:   [20]byte{0xaa, 1, 2, 3},
		Title:  "Новый фильм (2026) WEB-DL 1080p",
		Name:   "Новый фильм",
		Origin: p2p.OriginSpider,
	}
	if res, err = db.UpsertRecords([]p2p.Record{fresh}); err != nil || res.Inserted != 1 {
		t.Fatalf("UpsertRecords new = %#v, %v", res, err)
	}

	// Known hashes: both are indexed now, a stranger is not.
	var unknown [20]byte
	unknown[0] = 0xff
	known, err := db.KnownInfoHashes([][20]byte{trackerRec.Btih, fresh.Btih, unknown})
	if err != nil {
		t.Fatalf("KnownInfoHashes: %v", err)
	}
	if !known[0] || !known[1] || known[2] {
		t.Fatalf("KnownInfoHashes = %v, want [true true false]", known)
	}
	n, err := db.InfoHashCount()
	if err != nil || n != 2 {
		t.Fatalf("InfoHashCount = %d, %v", n, err)
	}
	if trackerRec.SearchName != "матрица" || trackerRec.ReleaseYear != 1999 {
		t.Fatalf("delta record = %#v", trackerRec)
	}
}

// Peers are only ever grown: a peer record signed with an older sequence
// number must not roll back what the node has already seen.
func TestPGDBPeers(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	if _, err := db.pool.Exec(ctx, `DELETE FROM jacorange_p2p_peers`); err != nil {
		t.Fatalf("clean peers: %v", err)
	}
	var key [32]byte
	key[0] = 7
	now := time.Now().UTC()
	peer := p2p.Peer{
		PublicKey:  key,
		Addr:       "10.0.0.1:6881",
		Name:       "nas",
		Seq:        5,
		LastSeen:   now,
		ValidUntil: now.Add(time.Hour),
		Active:     true,
	}
	if err := db.UpsertPeer(peer); err != nil {
		t.Fatalf("UpsertPeer: %v", err)
	}
	older := peer
	older.Seq = 2
	older.Addr = "10.0.0.9:6881"
	if err := db.UpsertPeer(older); err != nil {
		t.Fatalf("UpsertPeer older: %v", err)
	}
	peers, err := db.Peers(10)
	if err != nil {
		t.Fatalf("Peers: %v", err)
	}
	if len(peers) != 1 || peers[0].Seq != 5 || peers[0].Addr != "10.0.0.1:6881" {
		t.Fatalf("peers = %#v", peers)
	}
	if err := db.DeletePeer(key[:]); err != nil {
		t.Fatalf("DeletePeer: %v", err)
	}
	if peers, _ := db.Peers(10); len(peers) != 0 {
		t.Fatalf("peer survived deletion: %#v", peers)
	}
}

// Several torrents of one title share a kp_id, and the same kp_id is how the
// quality table finds them — so the column cannot be unique.
func TestPGDBSharedKpID(t *testing.T) {
	db := newTestDB(t)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	key := "дюна:dune"
	bucket := map[string]filedb.TorrentDetails{
		"https://tracker.example/a": {
			"trackerName": "rutracker",
			"url":         "https://tracker.example/a",
			"title":       "Дюна (2021) BDRip 1080p",
			"name":        "Дюна",
			"relased":     2021,
			"kp_id":       "4368585",
			"updateTime":  now,
			"magnet":      "magnet:?xt=urn:btih:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
			"types":       []string{"movie"},
		},
		"https://tracker.example/b": {
			"trackerName": "kinozal",
			"url":         "https://tracker.example/b",
			"title":       "Дюна (2021) WEB-DL 2160p",
			"name":        "Дюна",
			"relased":     2021,
			"kp_id":       "4368585",
			"updateTime":  now,
			"magnet":      "magnet:?xt=urn:btih:BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB",
			"types":       []string{"movie"},
		},
	}
	if err := db.SaveBucket(key, bucket, time.Now().UTC()); err != nil {
		t.Fatalf("SaveBucket with a shared kp_id: %v", err)
	}
	got, err := db.OpenRead(key)
	if err != nil || len(got) != 2 {
		t.Fatalf("OpenRead = %d, %v", len(got), err)
	}
}

func containsStr(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

// A private tracker mints its announce URL per account. The magnet a client
// (or a federation bundle) receives must not carry that credential.
func TestPGDBSearchMagnetHasNoCredential(t *testing.T) {
	db := newTestDB(t)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	const secret = "deadbeefcafe1234567890abcdef1234"
	bucket := map[string]filedb.TorrentDetails{
		"https://kinozal.example/9": {
			"trackerName": "kinozal",
			"url":         "https://kinozal.example/9",
			"title":       "Дюна (2021) WEB-DL 1080p",
			"name":        "Дюна",
			"relased":     2021,
			"updateTime":  now,
			"sid":         50,
			"magnet": "magnet:?xt=urn:btih:CCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCC" +
				"&tr=http%3A%2F%2Fdl.kinozal.tv%2Fannounce.php%3Fuk%3D" + secret +
				"&tr=udp%3A%2F%2Ftracker.opentrackr.org%3A1337%2Fannounce",
			"types": []string{"movie"},
		},
	}
	if err := db.SaveBucket("дюна:dune", bucket, time.Now().UTC()); err != nil {
		t.Fatalf("SaveBucket: %v", err)
	}
	items, err := db.Search("", "Дюна", "", 2021, 0)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("results = %d, want 1", len(items))
	}
	magnet, _ := items[0]["magnet"].(string)
	if strings.Contains(magnet, secret) || strings.Contains(magnet, "uk=") {
		t.Fatalf("magnet leaked the passkey: %s", magnet)
	}
	if !strings.Contains(magnet, "tracker.opentrackr.org") {
		t.Fatalf("magnet lost the public announce: %s", magnet)
	}
}
