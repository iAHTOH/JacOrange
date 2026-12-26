package p2p

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/anacrolix/dht/v2/bep44"
	"github.com/anacrolix/dht/v2/exts/getput"
	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/klauspost/compress/zstd"

	"jacorange/core"
	"jacorange/internal/atomicfile"
)

// maxPublicationBytes is the BEP 44 limit for a mutable item's value. The
// descriptor is a few dozen bytes; the check exists so a future field cannot
// silently make every publish fail at the DHT node.
const maxPublicationBytes = 900

// keepBundles is how many of our own deltas stay on disk. Older ones are only
// worth keeping while a subscriber might still be catching up, and a subscriber
// that fell further behind re-reads the newest bundle.
const keepBundles = 10

// Hard limits on bundles received from the network. A federation bundle is a
// small compressed JSONL file with at most 500 published rows; these bounds
// leave plenty of headroom while preventing an untrusted peer from making us
// download or decode an arbitrarily large torrent.
const (
	maxBundleBytes        = 32 << 20
	maxBundleFiles        = 1
	maxBundleRecords      = 20000
	maxBundleDecodedBytes = 64 << 20
)

// Publication is the BEP 44 value other nodes read: where the newest bundle
// lives and up to which sequence number it covers. It carries no torrent data
// — the bundle itself travels over BitTorrent, which is what makes a hundred
// subscribers cost one upload.
type Publication struct {
	V    int    `json:"v"`
	Seq  int64  `json:"seq"`
	Btih string `json:"btih"`
	Cnt  int    `json:"cnt"`
	Ts   int64  `json:"ts"`
}

// FederationStats is the federation half of /admin/p2p/status.
type FederationStats struct {
	PublishEnabled   bool   `json:"publish_enable"`
	SubscribeEnabled bool   `json:"subscribe_enable"`
	Cursor           int64  `json:"cursor"`
	LastPublish      string `json:"last_publish"`
	LastBundle       string `json:"last_bundle"`
	LastBundleCount  int    `json:"last_bundle_items"`
	PublishErrors    int64  `json:"publish_errors"`
	Peers            int    `json:"peers"`
	LastSubscribe    string `json:"last_subscribe"`
	BundlesIngested  int64  `json:"bundles_ingested"`
	RecordsIngested  int64  `json:"records_ingested"`
	SubscribeErrors  int64  `json:"subscribe_errors"`
}

// federationCursor is the publisher's bookmark, persisted so a restart
// continues the delta instead of republishing what everyone already has.
type federationCursor struct {
	LastSeq int64  `json:"last_seq"`
	Btih    string `json:"btih,omitempty"`
	Cnt     int    `json:"cnt,omitempty"`
	Ts      int64  `json:"ts,omitempty"`
}

// Federation is the BEP 44 publisher and consumer: it exports this node's
// deltas as torrents and imports the deltas of the peers the operator
// subscribed to.
type Federation struct {
	n *Node

	mu          sync.Mutex
	cursor      federationCursor
	bundlesMu   sync.Mutex
	bundleHash  map[string]metainfo.Hash // bundle file name → info-hash, so pruning can drop the torrent
	lastPublish time.Time
	lastSub     time.Time
	peers       int

	publishErrors   atomic.Int64
	subscribeErrors atomic.Int64
	bundlesIngested atomic.Int64
	recordsIngested atomic.Int64
}

func newFederation(n *Node) *Federation {
	f := &Federation{n: n, bundleHash: map[string]metainfo.Hash{}}
	f.loadCursor()
	return f
}

func (f *Federation) cursorPath() string {
	return filepath.Join(f.n.stateDir, "publish.json")
}

func (f *Federation) loadCursor() {
	b, err := os.ReadFile(f.cursorPath())
	if err != nil {
		return
	}
	var c federationCursor
	if err := json.Unmarshal(b, &c); err == nil {
		f.cursor = c
	}
}

func (f *Federation) saveCursor(c federationCursor) {
	f.mu.Lock()
	f.cursor = c
	f.mu.Unlock()
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return
	}
	if err := atomicfile.Write(f.cursorPath(), b, 0o644); err != nil {
		f.n.logf("p2p: save cursor: %v", err)
	}
}

func (f *Federation) Stats() FederationStats {
	cfg := f.n.cfg.Settings.Federation
	f.mu.Lock()
	st := FederationStats{
		PublishEnabled:   cfg.Enable,
		SubscribeEnabled: cfg.Enable,
		Cursor:           f.cursor.LastSeq,
		LastBundle:       f.cursor.Btih,
		LastBundleCount:  f.cursor.Cnt,
		Peers:            f.peers,
	}
	if !f.lastPublish.IsZero() {
		st.LastPublish = f.lastPublish.Format(time.RFC3339)
	}
	if !f.lastSub.IsZero() {
		st.LastSubscribe = f.lastSub.Format(time.RFC3339)
	}
	f.mu.Unlock()
	st.PublishErrors = f.publishErrors.Load()
	st.SubscribeErrors = f.subscribeErrors.Load()
	st.BundlesIngested = f.bundlesIngested.Load()
	st.RecordsIngested = f.recordsIngested.Load()
	return st
}

// Run drives the two timers. Both are independent: a node can publish without
// subscribing, which is what a pure seed looks like.
func (f *Federation) Run(ctx context.Context) {
	cfg := f.n.cfg.Settings.Federation
	f.ensureSubscriptions()
	pubEvery := cfg.PublishEvery()
	subEvery := cfg.SubscribeEvery()
	var wg sync.WaitGroup
	if cfg.Enable {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f.publishLoop(ctx, pubEvery)
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		f.subscribeLoop(ctx, subEvery)
	}()
	<-ctx.Done()
	wg.Wait()
}

func (f *Federation) publishLoop(ctx context.Context, every time.Duration) {
	// First publish runs after a short delay: the index needs a moment to fill
	// up and the DHT needs the bootstrap to finish.
	timer := time.NewTimer(2 * time.Minute)
	defer timer.Stop()
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			f.publishOnce(ctx)
		case <-tick.C:
			f.publishOnce(ctx)
		}
	}
}

// publishOnce exports the next delta, or re-announces the previous descriptor
// when there is nothing new. Re-announcing is not optional: BEP 44 nodes drop
// an item after a couple of hours, and a subscriber that polls in between would
// otherwise see nothing at all.
func (f *Federation) publishOnce(ctx context.Context) {
	minBatch := f.n.cfg.Settings.Federation.BundleItems()
	f.mu.Lock()
	cur := f.cursor
	f.mu.Unlock()

	recs, err := f.n.cfg.Store.Delta(cur.LastSeq, 500)
	if err != nil {
		f.publishErrors.Add(1)
		f.n.logf("p2p: publish: read delta: %v", err)
		return
	}
	// Private torrents never leave the node: their announce URLs carry the
	// owner's passkey and the swarm is not ours to share.
	public := make([]Record, 0, len(recs))
	maxSeq := cur.LastSeq
	for _, r := range recs {
		if r.SeqID > maxSeq {
			maxSeq = r.SeqID
		}
		if r.IsPrivate {
			continue
		}
		public = append(public, r)
	}
	if len(public) < minBatch {
		if cur.Btih != "" {
			f.announce(ctx, Publication{V: 1, Seq: cur.LastSeq, Btih: cur.Btih, Cnt: cur.Cnt, Ts: cur.Ts})
		}
		// The cursor stays put: those few public records are not lost, they
		// will travel with the next bundle once there are enough of them.
		// Re-reading at most `limit` rows per tick is cheaper than losing them.
		return
	}

	bundle, err := encodeBundle(public)
	if err != nil {
		f.publishErrors.Add(1)
		f.n.logf("p2p: publish: encode: %v", err)
		return
	}
	if len(bundle) > maxBundleBytes {
		f.publishErrors.Add(1)
		f.n.logf("p2p: publish: encoded bundle is %d bytes, limit is %d", len(bundle), maxBundleBytes)
		return
	}
	name := fmt.Sprintf("jacorange-%s-%d.jsonl.zst", f.n.key.PublicHex()[:8], maxSeq)
	path := filepath.Join(f.n.stateDir, "bundles", name)
	if err := atomicfile.Write(path, bundle, 0o644); err != nil {
		f.publishErrors.Add(1)
		f.n.logf("p2p: publish: write bundle: %v", err)
		return
	}
	btih, err := f.seedBundle(path)
	if err != nil {
		f.publishErrors.Add(1)
		f.n.logf("p2p: publish: seed bundle: %v", err)
		return
	}
	pub := Publication{V: 1, Seq: maxSeq, Btih: btih.HexString(), Cnt: len(public), Ts: time.Now().Unix()}
	if err := f.announce(ctx, pub); err != nil {
		f.publishErrors.Add(1)
		f.n.logf("p2p: publish: announce: %v", err)
		return
	}
	f.bundlesMu.Lock()
	f.bundleHash[name] = btih
	f.bundlesMu.Unlock()
	f.saveCursor(federationCursor{LastSeq: maxSeq, Btih: pub.Btih, Cnt: pub.Cnt, Ts: pub.Ts})
	f.pruneBundles(name)
	f.n.logf("p2p: published bundle %s (%d items, seq %d)", name, len(public), maxSeq)
}

// seedBundle turns a bundle file into a torrent and starts seeding it. PEX is
// left on, so subscribers help each other download what we published.
func (f *Federation) seedBundle(path string) (metainfo.Hash, error) {
	info := metainfo.Info{PieceLength: 64 * 1024}
	if err := info.BuildFromFilePath(path); err != nil {
		return metainfo.Hash{}, err
	}
	infoBytes, err := bencode.Marshal(info)
	if err != nil {
		return metainfo.Hash{}, err
	}
	mi := &metainfo.MetaInfo{InfoBytes: infoBytes}
	t, err := f.n.client.AddTorrent(mi)
	if err != nil {
		return metainfo.Hash{}, err
	}
	if err := t.VerifyData(); err != nil {
		return metainfo.Hash{}, err
	}
	return metainfo.Hash(t.InfoHash()), nil
}

// announce publishes the descriptor as a BEP 44 mutable item keyed by our
// public key. The sequence number is ours and grows monotonically, which is
// what makes a node that missed a publish adopt the newer one.
func (f *Federation) announce(ctx context.Context, pub Publication) error {
	payload, err := json.Marshal(pub)
	if err != nil {
		return err
	}
	if len(payload) > maxPublicationBytes {
		return fmt.Errorf("descriptor is %d bytes, BEP 44 allows %d", len(payload), maxPublicationBytes)
	}
	var pubKey [32]byte
	copy(pubKey[:], f.n.key.Public)
	target := bep44.MakeMutableTarget(pubKey, nil)

	actx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	_, err = getput.Put(actx, target, f.n.srv, nil, func(autoSeq int64) bep44.Put {
		seq := pub.Seq
		if autoSeq >= seq {
			seq = autoSeq + 1
		}
		put := bep44.Put{V: string(payload), K: &pubKey, Seq: seq}
		put.Sign(f.n.key.Private)
		return put
	})
	if err != nil {
		return err
	}
	f.mu.Lock()
	f.lastPublish = time.Now()
	f.mu.Unlock()
	return nil
}

// pruneBundles keeps the newest keepBundles published bundles and forgets the
// rest, both on disk and in the client.
func (f *Federation) pruneBundles(newest string) {
	dir := filepath.Join(f.n.stateDir, "bundles")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	prefix := "jacorange-" + f.n.key.PublicHex()[:8] + "-"
	var mine []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasPrefix(e.Name(), prefix) && strings.HasSuffix(e.Name(), ".jsonl.zst") {
			mine = append(mine, e.Name())
		}
	}
	if len(mine) == 0 {
		return
	}
	sort.Slice(mine, func(i, j int) bool { return bundleSeq(mine[i]) < bundleSeq(mine[j]) })
	ttl := f.n.cfg.Settings.Federation.BundleLifetime()
	cutoff := time.Now().Add(-ttl)
	for i, name := range mine {
		if name == newest {
			continue
		}
		expired := false
		if st, err := os.Stat(filepath.Join(dir, name)); err == nil {
			expired = st.ModTime().Before(cutoff)
		}
		// Too old, or pushed out of the newest keepBundles window.
		if expired || i < len(mine)-keepBundles {
			f.dropBundle(name)
		}
	}
}

func bundleSeq(name string) int64 {
	base := strings.TrimSuffix(name, ".jsonl.zst")
	i := strings.LastIndex(base, "-")
	if i < 0 {
		return 0
	}
	var n int64
	for _, r := range base[i+1:] {
		if r < '0' || r > '9' {
			return 0
		}
		n = n*10 + int64(r-'0')
	}
	return n
}

// dropBundle forgets a published bundle: the torrent leaves the client and the
// file leaves the disk. A bundle published before this process started has no
// info-hash to drop, which is fine — nothing seeds it either.
func (f *Federation) dropBundle(name string) {
	f.bundlesMu.Lock()
	h, known := f.bundleHash[name]
	delete(f.bundleHash, name)
	f.bundlesMu.Unlock()
	if known {
		if t, ok := f.n.client.Torrent(h); ok {
			t.Drop()
		}
	}
	_ = os.Remove(filepath.Join(f.n.stateDir, "bundles", name))
}

// bundleRecord is the JSONL row of a bundle. The fields are the ones another
// node needs to merge the record; everything derivable (search names) is
// recomputed on import, so a peer cannot inject a search alias that the record
// itself does not support.
type bundleRecord struct {
	Btih         string      `json:"btih"`
	Title        string      `json:"title"`
	Name         string      `json:"name"`
	OriginalName string      `json:"original_name,omitempty"`
	ReleaseYear  int         `json:"release_year,omitempty"`
	SizeBytes    int64       `json:"size_bytes,omitempty"`
	Quality      int         `json:"quality,omitempty"`
	VideoType    string      `json:"video_type,omitempty"`
	Voices       []string    `json:"voices,omitempty"`
	Languages    []string    `json:"languages,omitempty"`
	Seasons      []int       `json:"seasons,omitempty"`
	Types        []string    `json:"types,omitempty"`
	Files        []FileEntry `json:"files,omitempty"`
	Trackers     []string    `json:"trackers,omitempty"`
	Seeders      int         `json:"seeders,omitempty"`
	Leechers     int         `json:"leechers,omitempty"`
	KpID         string      `json:"kp_id,omitempty"`
	ImdbID       string      `json:"imdb_id,omitempty"`
}

func toBundleRecord(r Record) bundleRecord {
	return bundleRecord{
		Btih:         hex.EncodeToString(r.Btih[:]),
		Title:        r.Title,
		Name:         r.Name,
		OriginalName: r.OriginalName,
		ReleaseYear:  r.ReleaseYear,
		SizeBytes:    r.SizeBytes,
		Quality:      r.Quality,
		VideoType:    r.VideoType,
		Voices:       r.Voices,
		Languages:    r.Languages,
		Seasons:      r.Seasons,
		Types:        r.Types,
		Files:        r.Files,
		// Credentials never travel: an announce URL is cleaned the same way
		// the search API cleans it before putting it into a magnet.
		Trackers: core.CleanAnnounceList(r.Trackers),
		Seeders:  r.Seeders,
		Leechers: r.Leechers,
		KpID:     r.KpID,
		ImdbID:   r.ImdbID,
	}
}

// encodeBundle renders records as zstd-compressed JSONL.
func encodeBundle(recs []Record) ([]byte, error) {
	var buf bytes.Buffer
	enc, err := zstd.NewWriter(&buf, zstd.WithEncoderLevel(zstd.SpeedDefault))
	if err != nil {
		return nil, err
	}
	w := bufio.NewWriter(enc)
	for _, r := range recs {
		line, err := json.Marshal(toBundleRecord(r))
		if err != nil {
			enc.Close()
			return nil, err
		}
		if _, err := w.Write(append(line, '\n')); err != nil {
			enc.Close()
			return nil, err
		}
	}
	if err := w.Flush(); err != nil {
		enc.Close()
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// decodeBundle reads a zstd JSONL bundle. A line that does not parse is
// skipped rather than aborting the import: one bad row from a peer must not
// cost the whole delta, and the hash of every surviving row is verified.
func decodeBundle(data []byte) ([]Record, error) {
	return decodeBundleLimited(data, maxBundleRecords, maxBundleDecodedBytes)
}

func decodeBundleLimited(data []byte, maxRecords int, maxDecoded int64) ([]Record, error) {
	if len(data) > maxBundleBytes {
		return nil, fmt.Errorf("bundle size %d exceeds the %d-byte limit", len(data), maxBundleBytes)
	}
	dec, err := zstd.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	defer dec.Close()
	limited := &io.LimitedReader{R: dec, N: maxDecoded + 1}
	sc := bufio.NewScanner(limited)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	var out []Record
	for sc.Scan() {
		if consumed := maxDecoded + 1 - limited.N; consumed > maxDecoded {
			return nil, fmt.Errorf("decoded bundle exceeds the %d-byte limit", maxDecoded)
		}
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var br bundleRecord
		if err := json.Unmarshal(line, &br); err != nil {
			continue
		}
		rec, ok := fromBundleRecord(br)
		if !ok {
			continue
		}
		if len(out) >= maxRecords {
			return nil, fmt.Errorf("bundle has more than %d records", maxRecords)
		}
		out = append(out, rec)
	}
	if consumed := maxDecoded + 1 - limited.N; consumed > maxDecoded {
		return nil, fmt.Errorf("decoded bundle exceeds the %d-byte limit", maxDecoded)
	}
	if err := sc.Err(); err != nil {
		return out, err
	}
	return out, nil
}

func fromBundleRecord(br bundleRecord) (Record, bool) {
	raw, err := hex.DecodeString(strings.ToLower(strings.TrimSpace(br.Btih)))
	if err != nil || len(raw) != 20 {
		return Record{}, false
	}
	var rec Record
	copy(rec.Btih[:], raw)
	if rec.Btih == ([20]byte{}) {
		return Record{}, false
	}
	rec.Title = strings.TrimSpace(br.Title)
	rec.Name = strings.TrimSpace(br.Name)
	if rec.Title == "" && rec.Name == "" {
		return Record{}, false
	}
	if rec.Name == "" {
		rec.Name = rec.Title
	}
	if rec.Title == "" {
		rec.Title = rec.Name
	}
	rec.OriginalName = strings.TrimSpace(br.OriginalName)
	rec.SearchName = core.SearchName(rec.Name)
	rec.SearchOrigName = core.SearchName(rec.OriginalName)
	if rec.SearchOrigName == "" {
		rec.SearchOrigName = rec.SearchName
	}
	rec.ReleaseYear = br.ReleaseYear
	rec.SizeBytes = br.SizeBytes
	rec.Quality = br.Quality
	rec.VideoType = br.VideoType
	rec.Voices = br.Voices
	rec.Languages = br.Languages
	rec.Seasons = br.Seasons
	rec.Types = br.Types
	rec.Files = br.Files
	// The sender cleaned them already; this is the receiver's own guarantee.
	rec.Trackers = core.CleanAnnounceList(br.Trackers)
	rec.Seeders = br.Seeders
	rec.Leechers = br.Leechers
	rec.KpID = br.KpID
	rec.ImdbID = br.ImdbID
	rec.Origin = OriginBundle
	rec.Magnet = core.BuildMagnet(hex.EncodeToString(rec.Btih[:]), rec.Title, rec.Trackers, nil)
	return rec, true
}

// ensureSubscriptions turns the declarative bootstrap_peers list into rows in
// p2p_peers: a public key named in init.yaml is a subscription, level 1 unless
// the operator raised it in the database. Existing rows are left untouched, so
// a trust level granted at runtime is not reset by a restart.
func (f *Federation) ensureSubscriptions() {
	keys := f.n.cfg.Settings.Federation.BootstrapPeers
	if len(keys) == 0 {
		return
	}
	existing, err := f.n.cfg.Store.Peers(1000)
	if err != nil {
		f.n.logf("p2p: bootstrap peers: %v", err)
		return
	}
	known := make(map[[32]byte]bool, len(existing))
	for _, p := range existing {
		known[p.PublicKey] = true
	}
	now := time.Now().UTC()
	for _, raw := range keys {
		raw = strings.TrimSpace(strings.ToLower(raw))
		if raw == "" {
			continue
		}
		b, err := hex.DecodeString(raw)
		if err != nil || len(b) != 32 {
			f.n.logf("p2p: bootstrap peer %q is not a 32-byte hex public key", raw)
			continue
		}
		var key [32]byte
		copy(key[:], b)
		if known[key] {
			continue
		}
		peer := Peer{
			PublicKey:  key,
			Name:       "bootstrap:" + raw[:8],
			LastSeen:   now,
			ValidUntil: now.Add(24 * time.Hour),
			Active:     true,
			TrustLevel: 1,
		}
		if err := f.n.cfg.Store.UpsertPeer(peer); err != nil {
			f.n.logf("p2p: bootstrap peer %s: %v", raw[:8], err)
			continue
		}
		f.n.logf("p2p: subscribed to %s (trust 1)", raw[:8])
	}
}

// subscribeLoop polls the subscribed peers on a timer.
func (f *Federation) subscribeLoop(ctx context.Context, every time.Duration) {
	timer := time.NewTimer(45 * time.Second)
	defer timer.Stop()
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			f.subscribeOnce(ctx)
		case <-tick.C:
			f.subscribeOnce(ctx)
		}
	}
}

// subscribeOnce asks every active peer for its publication and imports what is
// newer than what we already have.
func (f *Federation) subscribeOnce(ctx context.Context) {
	peers, err := f.n.cfg.Store.Peers(200)
	if err != nil {
		f.subscribeErrors.Add(1)
		f.n.logf("p2p: subscribe: peers: %v", err)
		return
	}
	active := make([]Peer, 0, len(peers))
	for _, p := range peers {
		if p.Active && p.ValidUntil.After(time.Now()) {
			active = append(active, p)
		}
	}
	f.mu.Lock()
	f.peers = len(active)
	f.lastSub = time.Now()
	f.mu.Unlock()
	for _, p := range active {
		if ctx.Err() != nil {
			return
		}
		pctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
		n, err := f.pollPeer(pctx, p)
		cancel()
		if err != nil {
			f.subscribeErrors.Add(1)
			f.n.logf("p2p: subscribe %s: %v", hex.EncodeToString(p.PublicKey[:4]), err)
			continue
		}
		if n > 0 {
			f.n.logf("p2p: imported %d records from %s", n, hex.EncodeToString(p.PublicKey[:4]))
		}
	}
}

// pollPeer reads one peer's BEP 44 item and, when its sequence number moved
// past what we last imported, downloads the bundle it points at.
func (f *Federation) pollPeer(ctx context.Context, peer Peer) (int, error) {
	var pubKey [32]byte
	copy(pubKey[:], peer.PublicKey[:])
	target := bep44.MakeMutableTarget(pubKey, nil)
	res, _, err := getput.Get(ctx, target, f.n.srv, nil, nil)
	if err != nil {
		return 0, fmt.Errorf("bep44 get: %w", err)
	}
	if !res.Mutable {
		return 0, errors.New("bep44 item is immutable")
	}
	var payload string
	if err := bencode.Unmarshal(res.V, &payload); err != nil {
		return 0, fmt.Errorf("bep44 value: %w", err)
	}
	var pub Publication
	if err := json.Unmarshal([]byte(payload), &pub); err != nil {
		return 0, fmt.Errorf("descriptor: %w", err)
	}
	if pub.V != 1 || pub.Btih == "" {
		return 0, errors.New("descriptor: unsupported version")
	}
	if pub.Seq != res.Seq {
		return 0, fmt.Errorf("descriptor seq %d != signed seq %d", pub.Seq, res.Seq)
	}
	if pub.Seq <= peer.Seq {
		return 0, nil
	}

	records, err := f.fetchBundle(ctx, pub.Btih)
	if err != nil {
		return 0, fmt.Errorf("bundle %s: %w", pub.Btih, err)
	}
	accepted := make([]Record, 0, len(records))
	for _, rec := range records {
		if !trustAllows(peer.TrustLevel, rec) {
			continue
		}
		accepted = append(accepted, rec)
	}
	ingested := 0
	if len(accepted) > 0 {
		if _, err := f.n.cfg.Store.UpsertRecords(accepted); err != nil {
			return 0, fmt.Errorf("store: %w", err)
		}
		ingested = len(accepted)
		for _, rec := range accepted {
			f.n.known.Add(rec.Btih, rec.IsPrivate)
		}
	}
	peer.Seq = pub.Seq
	peer.LastSeen = time.Now().UTC()
	peer.ValidUntil = time.Now().UTC().Add(24 * time.Hour)
	if err := f.n.cfg.Store.UpsertPeer(peer); err != nil {
		return ingested, fmt.Errorf("peer cursor: %w", err)
	}
	f.bundlesIngested.Add(1)
	f.recordsIngested.Add(int64(ingested))
	return ingested, nil
}

// trustAllows is what p2p_peers.trust_level means: level 1 takes only records
// that came with a tracker (an announce list is what makes a record verifiable
// by anyone but the peer that signed it), level 2 takes everything the peer
// signed. A private record never travels down either path.
func trustAllows(trust int, rec Record) bool {
	if rec.IsPrivate {
		return false
	}
	if trust >= 2 {
		return true
	}
	return len(rec.Trackers) > 0
}

// fetchBundle downloads one bundle torrent and returns the records it carries.
// Peers come from the DHT: our DHT server is the only port we open, and the
// torrent client has its own DHT disabled.
func (f *Federation) fetchBundle(ctx context.Context, btihHex string) ([]Record, error) {
	var h metainfo.Hash
	if err := h.FromHexString(btihHex); err != nil {
		return nil, err
	}
	var hash [20]byte
	copy(hash[:], h[:])

	t, _ := f.n.client.AddTorrentInfoHash(h)
	defer t.Drop()
	t.SetMaxEstablishedConns(50)

	stop := f.feedPeers(ctx, t, hash)
	defer stop()

	waitCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	select {
	case <-waitCtx.Done():
		return nil, errors.New("metadata timeout")
	case <-t.GotInfo():
	}

	files := t.Files()
	fileSizes := make([]int64, 0, len(files))
	for _, file := range files {
		fileSizes = append(fileSizes, file.Length())
	}
	if err := validateBundleMeta(t.Length(), fileSizes); err != nil {
		return nil, err
	}
	rel := files[0].Path()
	clean := filepath.Clean(rel)
	if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(os.PathSeparator)) {
		return nil, fmt.Errorf("bundle has unsafe file path %q", rel)
	}

	t.DownloadAll()
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.NewTimer(4 * time.Minute)
	defer deadline.Stop()
	for {
		if t.BytesCompleted() >= t.Length() {
			break
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadline.C:
			return nil, errors.New("bundle download timeout")
		case <-ticker.C:
		}
	}

	path := filepath.Join(f.n.stateDir, "bundles", clean)
	data, err := readBundleFile(path)
	if err != nil {
		return nil, err
	}
	recs, err := decodeBundle(data)
	if err != nil {
		return nil, err
	}
	f.pruneForeignBundles(clean)
	return recs, nil
}

// validateBundleMeta enforces the bundle shape limits before any data is
// downloaded or decoded.
func validateBundleMeta(total int64, fileSizes []int64) error {
	if total < 0 || total > maxBundleBytes {
		return fmt.Errorf("bundle size %d exceeds the %d-byte limit", total, maxBundleBytes)
	}
	if len(fileSizes) == 0 {
		return errors.New("bundle has no files")
	}
	if len(fileSizes) > maxBundleFiles {
		return fmt.Errorf("bundle has %d files, maximum is %d", len(fileSizes), maxBundleFiles)
	}
	var sum int64
	for _, size := range fileSizes {
		if size < 0 || size > maxBundleBytes {
			return fmt.Errorf("bundle file size %d exceeds the %d-byte limit", size, maxBundleBytes)
		}
		sum += size
		if sum > maxBundleBytes {
			return fmt.Errorf("bundle files total %d exceeds the %d-byte limit", sum, maxBundleBytes)
		}
	}
	return nil
}

func readBundleFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil {
		return nil, err
	} else if st.Size() > maxBundleBytes {
		return nil, fmt.Errorf("bundle file size %d exceeds the %d-byte limit", st.Size(), maxBundleBytes)
	}
	b, err := io.ReadAll(io.LimitReader(f, maxBundleBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > maxBundleBytes {
		return nil, fmt.Errorf("bundle file exceeds the %d-byte limit", maxBundleBytes)
	}
	return b, nil
}

// pruneForeignBundles keeps the downloaded bundles of other nodes from filling
// the disk: only the newest keepBundles of them stay, everything else is
// removed. Our own published bundles are pruneBundles' business.
func (f *Federation) pruneForeignBundles(keepName string) {
	dir := filepath.Join(f.n.stateDir, "bundles")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	own := "jacorange-" + f.n.key.PublicHex()[:8] + "-"
	type item struct {
		name string
		mod  time.Time
	}
	var foreign []item
	for _, e := range entries {
		if e.IsDir() || strings.HasPrefix(e.Name(), own) {
			continue
		}
		if e.Name() == keepName {
			continue
		}
		if info, err := e.Info(); err == nil {
			foreign = append(foreign, item{name: e.Name(), mod: info.ModTime()})
		}
	}
	if len(foreign) < keepBundles {
		return
	}
	sort.Slice(foreign, func(i, j int) bool { return foreign[i].mod.After(foreign[j].mod) })
	for _, it := range foreign[keepBundles-1:] {
		_ = os.Remove(filepath.Join(dir, it.name))
	}
}

// feedPeers streams DHT peers for a hash into a torrent until the returned
// stop function is called.
func (f *Federation) feedPeers(ctx context.Context, t *torrent.Torrent, hash [20]byte) func() {
	return f.n.streamPeers(ctx, t, hash)
}
