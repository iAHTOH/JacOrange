package p2p

import (
	"context"
	"encoding/hex"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"

	"jacorange/app"
	"jacorange/core"
	"jacorange/storage"
)

// fakeStore is an in-memory Store: the federation and the spider are about
// decisions (what to publish, what to accept), not about SQL.
type fakeStore struct {
	records map[[20]byte]Record
	peers   map[[32]byte]Peer
	seq     int64
}

func newFakeStore() *fakeStore {
	return &fakeStore{records: map[[20]byte]Record{}, peers: map[[32]byte]Peer{}}
}

func (s *fakeStore) UpsertRecords(recs []Record) (UpsertResult, error) {
	var res UpsertResult
	for _, r := range recs {
		if _, ok := s.records[r.Btih]; ok {
			res.Updated++
		} else {
			res.Inserted++
		}
		if r.SeqID == 0 {
			s.seq++
			r.SeqID = s.seq
		} else if r.SeqID > s.seq {
			s.seq = r.SeqID
		}
		s.records[r.Btih] = r
	}
	return res, nil
}

func (s *fakeStore) InfoHashes(fn func(hash [20]byte, private bool) error) error {
	for h, r := range s.records {
		if err := fn(h, r.IsPrivate); err != nil {
			return err
		}
	}
	return nil
}

func (s *fakeStore) KnownInfoHashes(hashes [][20]byte) ([]bool, error) {
	out := make([]bool, len(hashes))
	for i, h := range hashes {
		_, out[i] = s.records[h]
	}
	return out, nil
}

func (s *fakeStore) FindByBTIH(_ context.Context, btih [20]byte) ([]storage.TorrentDetails, error) {
	if _, ok := s.records[btih]; !ok {
		return nil, nil
	}
	return []storage.TorrentDetails{{"magnet": core.BuildMagnet(core.EncodeBTIH(btih), "", nil, nil)}}, nil
}

func (s *fakeStore) InfoHashCount() (int64, error) { return int64(len(s.records)), nil }

func (s *fakeStore) FreshInfoHashes(limit int) ([][20]byte, error) {
	out := make([][20]byte, 0, limit)
	for h := range s.records {
		out = append(out, h)
		if len(out) == limit {
			break
		}
	}
	return out, nil
}

func (s *fakeStore) Delta(afterSeq int64, limit int) ([]Record, error) {
	var out []Record
	for _, r := range s.records {
		if r.SeqID > afterSeq {
			out = append(out, r)
		}
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].SeqID < out[j-1].SeqID; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *fakeStore) Peers(limit int) ([]Peer, error) {
	out := make([]Peer, 0, len(s.peers))
	for _, p := range s.peers {
		out = append(out, p)
		if limit > 0 && len(out) == limit {
			break
		}
	}
	return out, nil
}

func (s *fakeStore) UpsertPeer(p Peer) error {
	if cur, ok := s.peers[p.PublicKey]; ok {
		if cur.Seq > p.Seq {
			p.Seq = cur.Seq
		}
	}
	s.peers[p.PublicKey] = p
	return nil
}

func (s *fakeStore) DeletePeer(publicKey []byte) error {
	if len(publicKey) == 32 {
		var k [32]byte
		copy(k[:], publicKey)
		delete(s.peers, k)
	}
	return nil
}

// testNode builds the bare minimum a unit test needs: settings, a store, a
// state dir and a node key. No DHT socket, no torrent client.
func testNode(t *testing.T, store Store, settings app.P2PSettings) *Node {
	t.Helper()
	if settings.StateDir == "" {
		settings.StateDir = t.TempDir()
	}
	if err := os.MkdirAll(filepath.Join(settings.StateDir, "bundles"), 0o755); err != nil {
		t.Fatal(err)
	}
	key, err := LoadOrCreateKey(filepath.Join(settings.StateDir, "node.key"))
	if err != nil {
		t.Fatal(err)
	}
	return &Node{
		cfg:      Config{Settings: settings, Store: store, Logf: func(string, ...any) {}},
		logf:     func(string, ...any) {},
		key:      key,
		stateDir: settings.StateDir,
		peers:    newPeerCache(1000, time.Hour),
		known:    newKnownSet(),
	}
}

func TestEnsureSubscriptions(t *testing.T) {
	store := newFakeStore()
	keyA := strings.Repeat("aa", 32)
	keyB := strings.Repeat("bb", 32)
	settings := app.P2PSettings{
		Federation: app.P2PFederationSettings{
			Enable:         true,
			BootstrapPeers: []string{keyA, "not-a-key", keyB, strings.ToUpper(keyA)},
		},
	}
	n := testNode(t, store, settings)
	f := newFederation(n)
	f.ensureSubscriptions()

	if len(store.peers) != 2 {
		t.Fatalf("peers = %d, want 2 (invalid key and duplicate must be skipped)", len(store.peers))
	}
	for _, p := range store.peers {
		if !p.Active || p.TrustLevel != 1 || !p.ValidUntil.After(time.Now()) {
			t.Errorf("bootstrap peer = %+v, want active, trust 1, valid in the future", p)
		}
	}

	// A trust level raised at runtime survives a restart: the declarative list
	// must not reset it to 1.
	raw, _ := hex.DecodeString(keyA)
	var pk [32]byte
	copy(pk[:], raw)
	cur := store.peers[pk]
	cur.TrustLevel = 2
	store.peers[pk] = cur

	f2 := newFederation(n)
	f2.ensureSubscriptions()
	if got := store.peers[pk].TrustLevel; got != 2 {
		t.Fatalf("trust level reset to %d by bootstrap", got)
	}
}

func TestFederationCursorSurvivesRestart(t *testing.T) {
	store := newFakeStore()
	settings := app.P2PSettings{Federation: app.P2PFederationSettings{Enable: true}}
	n := testNode(t, store, settings)

	f := newFederation(n)
	f.saveCursor(federationCursor{LastSeq: 42, Btih: strings.Repeat("cd", 20), Cnt: 7})

	// A fresh Federation reads the same file: the delta continues from 42
	// instead of republishing what every subscriber already has.
	f2 := newFederation(n)
	if got := f2.cursor.LastSeq; got != 42 {
		t.Fatalf("cursor after restart = %d, want 42", got)
	}
	if got := f2.cursor.Btih; got != strings.Repeat("cd", 20) {
		t.Fatalf("cursor bundle after restart = %q", got)
	}
	b, err := os.ReadFile(filepath.Join(n.stateDir, "publish.json"))
	if err != nil {
		t.Fatalf("publish.json: %v", err)
	}
	if !strings.Contains(string(b), "last_seq") {
		t.Fatalf("publish.json = %s", b)
	}
}

// pruneBundles keeps the newest keepBundles bundles and every bundle that is
// still inside bundle_ttl.
func TestPruneBundlesKeepsNewestAndFresh(t *testing.T) {
	store := newFakeStore()
	settings := app.P2PSettings{
		Federation: app.P2PFederationSettings{Enable: true, BundleTTL: "24h"},
	}
	n := testNode(t, store, settings)
	f := newFederation(n)

	dir := filepath.Join(n.stateDir, "bundles")
	prefix := "jacorange-" + n.key.PublicHex()[:8] + "-"
	var names []string
	for i := 1; i <= keepBundles+4; i++ {
		name := prefix + itoa(i) + ".jsonl.zst"
		names = append(names, name)
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// One foreign file must be left alone.
	foreign := filepath.Join(dir, "someone-else.jsonl.zst")
	if err := os.WriteFile(foreign, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	newest := names[len(names)-1]
	f.pruneBundles(newest)

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var kept []string
	for _, e := range entries {
		kept = append(kept, e.Name())
	}
	if len(kept) != keepBundles+1 {
		t.Fatalf("kept %d files, want %d (bundle_ttl keeps the fresh ones, foreign file untouched): %v",
			len(kept), keepBundles+1, kept)
	}
	has := func(name string) bool {
		for _, k := range kept {
			if k == name {
				return true
			}
		}
		return false
	}
	if !contains(kept, "someone-else.jsonl.zst") {
		t.Error("a foreign bundle was deleted")
	}
	if !has(newest) {
		t.Error("the newest bundle was deleted")
	}
	if has(names[0]) {
		t.Error("the oldest bundle survived the prune")
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}

func TestBundleSeqParsing(t *testing.T) {
	cases := map[string]int64{
		"jacorange-deadbeef-17.jsonl.zst":     17,
		"jacorange-00000000-100500.jsonl.zst": 100500,
		"jacorange-deadbeef-x.jsonl.zst":      0,
		"nonsense":                            0,
	}
	for name, want := range cases {
		if got := bundleSeq(name); got != want {
			t.Errorf("bundleSeq(%q) = %d, want %d", name, got, want)
		}
	}
}

func TestDecodeBundleEmpty(t *testing.T) {
	data, err := encodeBundle(nil)
	if err != nil {
		t.Fatalf("encodeBundle(nil): %v", err)
	}
	got, err := decodeBundle(data)
	if err != nil {
		t.Fatalf("decodeBundle: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("decoded %d records from an empty bundle", len(got))
	}
}

// The publish path is where the whole federation can silently break: a bundle
// that seeds but whose info-hash does not match its content, or a receiver that
// cannot get the metadata back. This test runs the real torrent clients over
// loopback: publisher seeds, subscriber downloads, records come out equal.
func TestSeedAndFetchBundleOverLoopback(t *testing.T) {
	store := newFakeStore()
	settings := app.P2PSettings{Federation: app.P2PFederationSettings{Enable: true}}
	pub := testNode(t, store, settings)

	pubClient, err := newTorrentClient(filepath.Join(pub.stateDir, "bundles"))
	if err != nil {
		t.Fatalf("publisher client: %v", err)
	}
	defer pubClient.Close()
	pub.client = pubClient

	// The subscriber lives in its own state dir: nothing of the publisher's
	// files is visible to it.
	sub := testNode(t, store, app.P2PSettings{
		StateDir:   t.TempDir(),
		Federation: app.P2PFederationSettings{Enable: true},
	})
	subClient, err := newTorrentClient(filepath.Join(sub.stateDir, "bundles"))
	if err != nil {
		t.Fatalf("subscriber client: %v", err)
	}
	defer subClient.Close()
	sub.client = subClient

	h := hashOf(21)
	rec := Record{
		Btih:        h,
		Title:       "Джозефина (2026) WEBRip 1080p",
		Name:        "Джозефина",
		ReleaseYear: 2026,
		Trackers:    []string{"http://bt.example.org/announce?passkey=SECRET"},
	}
	data, err := encodeBundle([]Record{rec})
	if err != nil {
		t.Fatalf("encodeBundle: %v", err)
	}
	path := filepath.Join(pub.stateDir, "bundles", "test-bundle.jsonl.zst")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	btih, err := newFederation(pub).seedBundle(path)
	if err != nil {
		t.Fatalf("seedBundle: %v", err)
	}

	// Hand the subscriber the publisher's address the way a DHT get_peers
	// would: the only thing a subscriber ever learns from the network.
	subAddr := net.JoinHostPort("127.0.0.1", itoa(pubClient.LocalPort()))
	sub.peers.Add([20]byte(btih), addrPort(t, subAddr))

	// fetchBundle looks for the file in its own bundles dir; give the
	// subscriber a torrent that is not seeded locally.
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	tor, _ := subClient.AddTorrentInfoHash(metainfo.Hash(btih))
	defer tor.Drop()
	tor.SetMaxEstablishedConns(10)
	tor.AddPeers([]torrent.PeerInfo{{Addr: addrPort(t, subAddr), Source: torrent.PeerSourceDhtGetPeers}})

	select {
	case <-tor.GotInfo():
	case <-ctx.Done():
		t.Fatal("metadata did not arrive over loopback")
	}
	tor.DownloadAll()
	for tor.BytesCompleted() < tor.Length() {
		if ctx.Err() != nil {
			t.Fatalf("bundle did not download: %d/%d bytes", tor.BytesCompleted(), tor.Length())
		}
		time.Sleep(50 * time.Millisecond)
	}

	files := tor.Files()
	if len(files) != 1 {
		t.Fatalf("bundle has %d files, want 1", len(files))
	}
	got, err := os.ReadFile(filepath.Join(sub.stateDir, "bundles", files[0].Path()))
	if err != nil {
		t.Fatalf("read downloaded bundle: %v", err)
	}
	recs, err := decodeBundle(got)
	if err != nil {
		t.Fatalf("decodeBundle: %v", err)
	}
	if len(recs) != 1 || recs[0].Btih != h || recs[0].Title != rec.Title {
		t.Fatalf("round trip over the wire lost data: %+v", recs)
	}
	if strings.Contains(string(got), "SECRET") {
		t.Fatal("the passkey travelled inside the bundle")
	}
}

// A bundle older than bundle_ttl is dropped even when there are fewer than
// keepBundles of them: nobody can fetch an infohash this node no longer seeds
// after a restart, so keeping it on disk only misleads.
func TestPruneBundlesExpiresOld(t *testing.T) {
	store := newFakeStore()
	settings := app.P2PSettings{Federation: app.P2PFederationSettings{Enable: true, BundleTTL: "1h"}}
	n := testNode(t, store, settings)
	f := newFederation(n)

	dir := filepath.Join(n.stateDir, "bundles")
	old := filepath.Join(dir, "jacorange-"+n.key.PublicHex()[:8]+"-1.jsonl.zst")
	fresh := filepath.Join(dir, "jacorange-"+n.key.PublicHex()[:8]+"-2.jsonl.zst")
	for _, p := range []string{old, fresh} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}

	f.pruneBundles(fresh)

	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Error("an expired bundle survived the prune")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Errorf("a fresh bundle was deleted: %v", err)
	}
}

// Bundles other nodes handed us must not pile up on disk: the newest
// keepBundles stay, the rest go, and our own published bundles are untouched.
func TestPruneForeignBundles(t *testing.T) {
	store := newFakeStore()
	settings := app.P2PSettings{Federation: app.P2PFederationSettings{Enable: true}}
	n := testNode(t, store, settings)
	f := newFederation(n)

	dir := filepath.Join(n.stateDir, "bundles")
	own := "jacorange-" + n.key.PublicHex()[:8] + "-1.jsonl.zst"
	if err := os.WriteFile(filepath.Join(dir, own), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	var names []string
	for i := 0; i < keepBundles+3; i++ {
		name := "somenode-" + itoa(i) + ".jsonl.zst"
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		ts := time.Now().Add(time.Duration(i) * time.Second)
		if err := os.Chtimes(path, ts, ts); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}

	f.pruneForeignBundles(names[len(names)-1])

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var kept []string
	for _, e := range entries {
		kept = append(kept, e.Name())
	}
	if !contains(kept, own) {
		t.Error("our own published bundle was deleted")
	}
	foreignKept := 0
	for _, k := range kept {
		if k != own {
			foreignKept++
		}
	}
	if foreignKept != keepBundles {
		t.Fatalf("foreign bundles kept = %d, want %d: %v", foreignKept, keepBundles, kept)
	}
	if contains(kept, names[0]) {
		t.Error("the oldest foreign bundle survived")
	}
}
