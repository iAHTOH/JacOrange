package pgdb

import (
	"context"
	"encoding/hex"
	"testing"
	"time"

	"jacorange/internal/p2p"
	"jacorange/storage"
)

// decodeBtih turns the sample hex info-hash into the 20-byte key the P2P layer
// works with.
func decodeBtih(t *testing.T, s string) [20]byte {
	t.Helper()
	raw, err := hex.DecodeString(s)
	if err != nil || len(raw) != 20 {
		t.Fatalf("bad btih %q: %v", s, err)
	}
	var h [20]byte
	copy(h[:], raw)
	return h
}

func sampleP2PRecord(t *testing.T) p2p.Record {
	t.Helper()
	now := time.Now().UTC()
	return p2p.Record{
		Btih:         decodeBtih(t, "0123456789ABCDEF0123456789ABCDEF01234567"),
		Title:        "Матрица (1999)",
		Name:         "Матрица",
		OriginalName: "The Matrix",
		ReleaseYear:  1999,
		SizeBytes:    8_000_000_000,
		Quality:      1080,
		VideoType:    "BDRip",
		Voices:       []string{"дубляж"},
		Languages:    []string{"ru"},
		Types:        []string{"movie"},
		Trackers:     []string{"udp://tracker.example:1337/announce"},
		Files:        []p2p.FileEntry{{Path: "matrix.mkv", Length: 8_000_000_000}},
		IsPrivate:    false,
		Origin:       p2p.OriginSpider,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
}

// A record nobody indexed on a tracker becomes its own row, and a second
// delivery of the same record is a no-op — the seq cursor must not move, or the
// federation would republish the torrent on every announcement.
func TestPGDBP2PUpsertRecords(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	rec := sampleP2PRecord(t)

	res, err := db.UpsertRecords([]p2p.Record{rec})
	if err != nil {
		t.Fatalf("UpsertRecords: %v", err)
	}
	if res.Inserted != 1 || res.Updated != 0 || res.Unchanged != 0 {
		t.Fatalf("first upsert = %+v", res)
	}
	var (
		rows  int
		seq   int64
		url   string
		label string
	)
	if err := db.pool.QueryRow(ctx, `SELECT count(*), max(seq_id) FROM torrents`).Scan(&rows, &seq); err != nil {
		t.Fatalf("count: %v", err)
	}
	if rows != 1 {
		t.Fatalf("rows = %d, want 1", rows)
	}
	if err := db.pool.QueryRow(ctx, `SELECT url, tracker FROM torrents`).Scan(&url, &label); err != nil {
		t.Fatalf("select: %v", err)
	}
	if url == "" || label != "dht" {
		t.Fatalf("synthetic row: url=%q tracker=%q", url, label)
	}
	key := db.FindTorrentKeyByMagnet(url)
	if key == "" {
		t.Fatal("FindTorrentKeyByMagnet finds nothing for the synthetic row")
	}

	// Same record again: nothing changed, nothing written.
	res, err = db.UpsertRecords([]p2p.Record{rec})
	if err != nil {
		t.Fatalf("UpsertRecords second: %v", err)
	}
	if res.Inserted != 0 || res.Updated != 0 || res.Unchanged != 1 {
		t.Fatalf("second upsert = %+v", res)
	}
	var seq2 int64
	if err := db.pool.QueryRow(ctx, `SELECT max(seq_id) FROM torrents`).Scan(&seq2); err != nil {
		t.Fatalf("seq: %v", err)
	}
	if seq2 != seq {
		t.Fatalf("seq_id moved on an unchanged record: %d → %d", seq, seq2)
	}

	// The record brought a file list; it must appear on the row.
	got, err := db.OpenRead(key)
	if err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("bucket = %d, want 1", len(got))
	}
	var stored storage.TorrentDetails
	for _, v := range got {
		stored = v
	}
	files, ok := stored["files"].([]any)
	if !ok || len(files) != 1 {
		t.Fatalf("files = %#v", stored["files"])
	}

	// The index answers by info-hash.
	known, err := db.KnownInfoHashes([][20]byte{rec.Btih, decodeBtih(t, "FEDCBA9876543210FEDCBA9876543210FEDCBA98")})
	if err != nil {
		t.Fatalf("KnownInfoHashes: %v", err)
	}
	if !known[0] || known[1] {
		t.Fatalf("KnownInfoHashes = %v, want [true false]", known)
	}
	n, err := db.InfoHashCount()
	if err != nil || n != 1 {
		t.Fatalf("InfoHashCount = %d, %v", n, err)
	}
}

// A torrent a tracker already has must gain what the network knows (the file
// list, an announce URL) without losing what the tracker reported.
func TestPGDBP2PFoldsIntoExistingRows(t *testing.T) {
	db := newTestDB(t)
	key, bucket := sampleTorrents()
	if err := db.SaveBucket(key, bucket, time.Now().UTC()); err != nil {
		t.Fatalf("SaveBucket: %v", err)
	}
	rec := sampleP2PRecord(t)
	rec.Title = "Some other title the spider read from the file names"
	rec.Trackers = []string{"udp://spider.example:1337/announce"}

	res, err := db.UpsertRecords([]p2p.Record{rec})
	if err != nil {
		t.Fatalf("UpsertRecords: %v", err)
	}
	if res.Inserted != 0 || res.Updated != 1 {
		t.Fatalf("upsert = %+v", res)
	}
	got, err := db.OpenRead(key)
	if err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("rows = %d, want 1 — the record must fold into the existing row", len(got))
	}
	row := got["https://tracker.example/1"]
	if asString(row["title"]) != "Матрица (1999) BDRip 1080p" {
		t.Fatalf("the tracker's title was overwritten: %#v", row["title"])
	}
	if len(asStringSlice(row["trackers"])) == 0 {
		t.Fatalf("announce list did not arrive: %#v", row["trackers"])
	}
	if len(fileEntries(row["files"])) != 1 {
		t.Fatalf("files did not arrive: %#v", row["files"])
	}
}

// Two trackers carrying the same release are two rows (the flat table's
// identity is the posting) and one record in the federation's delta.
func TestPGDBDeltaFoldsPostingsOfOneTorrent(t *testing.T) {
	db := newTestDB(t)
	key, bucket := sampleTorrents()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	bucket["https://tracker.example/2"] = storage.TorrentDetails{
		"trackerName": "kinozal",
		"url":         "https://tracker.example/2",
		"title":       "Матрица (1999) BDRip 1080p",
		"name":        "Матрица",
		"relased":     1999,
		"magnet":      "magnet:?xt=urn:btih:0123456789ABCDEF0123456789ABCDEF01234567",
		"createTime":  now,
		"updateTime":  now,
		"sid":         50,
		"types":       []string{"movie"},
	}
	if err := db.SaveBucket(key, bucket, time.Now().UTC()); err != nil {
		t.Fatalf("SaveBucket: %v", err)
	}
	var rows int
	if err := db.pool.QueryRow(context.Background(), `SELECT count(*) FROM torrents`).Scan(&rows); err != nil {
		t.Fatalf("count: %v", err)
	}
	if rows != 2 {
		t.Fatalf("rows = %d, want 2 — one per tracker posting", rows)
	}

	delta, err := db.Delta(0, 100)
	if err != nil {
		t.Fatalf("Delta: %v", err)
	}
	if len(delta) != 1 {
		t.Fatalf("delta = %d records, want 1 (folded by btih)", len(delta))
	}
	rec := delta[0]
	if len(rec.Trackers) != 0 && len(rec.RawMeta) == 0 {
		t.Logf("delta record: %+v", rec)
	}
	if rec.Seeders != 100 {
		t.Fatalf("seeders = %d, want the best of the two trackers (100)", rec.Seeders)
	}
	if rec.Title != "Матрица (1999) BDRip 1080p" {
		t.Fatalf("title = %q", rec.Title)
	}
	// A cursor past the newest seq_id yields nothing.
	if again, err := db.Delta(rec.SeqID, 100); err != nil || len(again) != 0 {
		t.Fatalf("Delta after cursor = %d, %v", len(again), err)
	}
}

// Seeder counts move on every parse; they must not move the federation's
// cursor, or every torrent would be republished on every cycle.
func TestPGDBResaveKeepsCursor(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	key, bucket := sampleTorrents()
	if err := db.SaveBucket(key, bucket, time.Now().UTC()); err != nil {
		t.Fatalf("SaveBucket: %v", err)
	}
	var seq1 int64
	if err := db.pool.QueryRow(ctx, `SELECT max(seq_id) FROM torrents`).Scan(&seq1); err != nil {
		t.Fatalf("seq: %v", err)
	}
	rec := bucket["https://tracker.example/1"]
	rec["sid"] = 999
	rec["pir"] = 77
	if err := db.SaveBucket(key, bucket, time.Now().UTC()); err != nil {
		t.Fatalf("SaveBucket second: %v", err)
	}
	var seq2 int64
	if err := db.pool.QueryRow(ctx, `SELECT max(seq_id) FROM torrents`).Scan(&seq2); err != nil {
		t.Fatalf("seq: %v", err)
	}
	if seq2 != seq1 {
		t.Fatalf("seq_id moved on a seeder-only change: %d → %d", seq1, seq2)
	}
	rec["title"] = "Матрица (1999) BDRip 1080p | remaster"
	if err := db.SaveBucket(key, bucket, time.Now().UTC()); err != nil {
		t.Fatalf("SaveBucket third: %v", err)
	}
	var seq3 int64
	if err := db.pool.QueryRow(ctx, `SELECT max(seq_id) FROM torrents`).Scan(&seq3); err != nil {
		t.Fatalf("seq: %v", err)
	}
	if seq3 <= seq1 {
		t.Fatalf("seq_id did not move on a title change: %d → %d", seq1, seq3)
	}
}

// A probe verdict belongs to the tracks analyzer: a parser re-reading the
// bucket must not reset it, and the languages it heard must survive.
func TestPGDBResaveKeepsFfprobe(t *testing.T) {
	db := newTestDB(t)
	key, bucket := sampleTorrents()
	if err := db.SaveBucket(key, bucket, time.Now().UTC()); err != nil {
		t.Fatalf("SaveBucket: %v", err)
	}
	rec := bucket["https://tracker.example/1"]
	magnet := asString(rec["magnet"])
	if err := db.UpdateTorrentFfprobeInfo(key, magnet, 1, map[string]any{"duration": 123.0}, []string{"Russian"}); err != nil {
		t.Fatalf("UpdateTorrentFfprobeInfo: %v", err)
	}
	// The parser re-reads the bucket (as it does on every cycle) and saves the
	// record back unchanged.
	read, err := db.OpenRead(key)
	if err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	if err := db.SaveBucket(key, read, time.Now().UTC()); err != nil {
		t.Fatalf("SaveBucket re-read: %v", err)
	}
	got, err := db.OpenRead(key)
	if err != nil {
		t.Fatalf("OpenRead second: %v", err)
	}
	after := got["https://tracker.example/1"]
	if asInt(after["ffprobe_tryingdata"]) != 1 {
		t.Fatalf("ffprobe_tryingdata lost: %#v", after["ffprobe_tryingdata"])
	}
	if _, ok := after["ffprobe"].(map[string]any); !ok {
		t.Fatalf("ffprobe lost: %#v", after["ffprobe"])
	}
	if langs := asStringSlice(after["languages"]); len(langs) != 1 || langs[0] != "russian" {
		t.Fatalf("languages = %#v", after["languages"])
	}
}

// Private torrents are indexed but never announced to the DHT.
func TestPGDBP2PPrivateNotAnnounced(t *testing.T) {
	db := newTestDB(t)
	rec := sampleP2PRecord(t)
	rec.IsPrivate = true
	if _, err := db.UpsertRecords([]p2p.Record{rec}); err != nil {
		t.Fatalf("UpsertRecords: %v", err)
	}
	var private bool
	if err := db.InfoHashes(func(hash [20]byte, p bool) error {
		private = p
		return nil
	}); err != nil {
		t.Fatalf("InfoHashes: %v", err)
	}
	if !private {
		t.Fatal("InfoHashes reported the torrent as public")
	}
	fresh, err := db.FreshInfoHashes(10)
	if err != nil {
		t.Fatalf("FreshInfoHashes: %v", err)
	}
	if len(fresh) != 0 {
		t.Fatalf("FreshInfoHashes returned a private torrent: %v", fresh)
	}
}

func TestPGDBPeers(t *testing.T) {
	db := newTestDB(t)
	if _, err := db.pool.Exec(context.Background(), `DELETE FROM p2p_peers`); err != nil {
		t.Fatalf("clean peers: %v", err)
	}
	now := time.Now().UTC()
	peer := p2p.Peer{
		Addr: "1.2.3.4:9117", Name: "node-a", Seq: 5,
		LastSeen: now, ValidUntil: now.Add(time.Hour), Active: true, TrustLevel: 7,
	}
	copy(peer.PublicKey[:], []byte("01234567890123456789012345678901"))
	if err := db.UpsertPeer(peer); err != nil {
		t.Fatalf("UpsertPeer: %v", err)
	}
	// A stale sequence number must not roll the record back.
	stale := peer
	stale.Seq = 3
	stale.Addr = "9.9.9.9:9117"
	stale.Name = "old-name"
	if err := db.UpsertPeer(stale); err != nil {
		t.Fatalf("UpsertPeer stale: %v", err)
	}
	peers, err := db.Peers(10)
	if err != nil {
		t.Fatalf("Peers: %v", err)
	}
	if len(peers) != 1 {
		t.Fatalf("peers = %d, want 1", len(peers))
	}
	if peers[0].Addr != "1.2.3.4:9117" || peers[0].Name != "node-a" || peers[0].Seq != 5 {
		t.Fatalf("peer = %+v (stale record won)", peers[0])
	}
	if peers[0].TrustLevel != 2 {
		t.Fatalf("trust level = %d, want clamped to 2", peers[0].TrustLevel)
	}
	if err := db.DeletePeer(peer.PublicKey[:]); err != nil {
		t.Fatalf("DeletePeer: %v", err)
	}
	if left, _ := db.Peers(10); len(left) != 0 {
		t.Fatalf("peers after delete = %d", len(left))
	}
}

func TestPGDBPeersExcludeExpired(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	if _, err := db.pool.Exec(ctx, `DELETE FROM p2p_peers`); err != nil {
		t.Fatalf("clean peers: %v", err)
	}
	now := time.Now().UTC()
	valid := p2p.Peer{Addr: "1.2.3.4:9117", Name: "valid", Seq: 2,
		LastSeen: now, ValidUntil: now.Add(time.Hour), Active: true, TrustLevel: 1}
	expired := p2p.Peer{Addr: "5.6.7.8:9117", Name: "expired", Seq: 2,
		LastSeen: now, ValidUntil: now.Add(-time.Hour), Active: true, TrustLevel: 1}
	copy(valid.PublicKey[:], []byte("11111111111111111111111111111111"))
	copy(expired.PublicKey[:], []byte("22222222222222222222222222222222"))
	if err := db.UpsertPeer(valid); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertPeer(expired); err != nil {
		t.Fatal(err)
	}
	peers, err := db.Peers(10)
	if err != nil {
		t.Fatalf("Peers: %v", err)
	}
	if len(peers) != 1 || peers[0].Name != "valid" {
		t.Fatalf("Peers = %+v, want only the valid peer", peers)
	}
}

func TestPGDBUpsertRecordsBatch(t *testing.T) {
	db := newTestDB(t)
	rec1 := sampleP2PRecord(t)
	rec2 := sampleP2PRecord(t)
	h2 := decodeBtih(t, "FEDCBA9876543210FEDCBA9876543210FEDCBA98")
	rec2.Btih = h2
	rec2.Title = "Другой"
	rec2.Magnet = ""
	res, err := db.UpsertRecords([]p2p.Record{rec1, rec2})
	if err != nil {
		t.Fatalf("UpsertRecords batch: %v", err)
	}
	if res.Inserted != 2 {
		t.Fatalf("inserted = %d, want 2", res.Inserted)
	}
	var rows int
	if err := db.pool.QueryRow(context.Background(), `SELECT count(*) FROM torrents`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 2 {
		t.Fatalf("rows = %d, want 2", rows)
	}
}
