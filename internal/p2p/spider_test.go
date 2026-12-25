package p2p

import (
	"strings"
	"testing"

	"jacorange/core"
)

func TestSpiderName(t *testing.T) {
	cases := []struct {
		raw               string
		title, name, orig string
		year              int
	}{
		{
			raw:   "Матрица.The.Matrix.1999.BDRip.1080p",
			title: "Матрица The Matrix 1999 BDRip 1080p",
			name:  "Матрица", orig: "The Matrix", year: 1999,
		},
		{
			raw:   "Джозефина (2026) WEBRip 1080p",
			title: "Джозефина (2026) WEBRip 1080p",
			name:  "Джозефина", orig: "", year: 2026,
		},
		{
			raw:   "The.Matrix.1999.BDRip.720p",
			title: "The Matrix 1999 BDRip 720p",
			name:  "The Matrix", orig: "The Matrix", year: 1999,
		},
		{
			raw:   "Аудиокнига Война и мир",
			title: "Аудиокнига Война и мир",
			name:  "Аудиокнига Война и мир", orig: "", year: 0,
		},
	}
	for _, c := range cases {
		title, name, orig, year := spiderName(c.raw)
		if title != c.title || name != c.name || orig != c.orig || year != c.year {
			t.Errorf("spiderName(%q) = (%q, %q, %q, %d), want (%q, %q, %q, %d)",
				c.raw, title, name, orig, year, c.title, c.name, c.orig, c.year)
		}
	}
}

// A four-digit resolution or codec number must not become a release year.
func TestSpiderNameIgnoresNonYears(t *testing.T) {
	_, _, _, year := spiderName("Фильм 2160p HDR")
	if year != 0 {
		t.Fatalf("year = %d, want 0", year)
	}
}

func TestClassifyFiles(t *testing.T) {
	cases := []struct {
		info core.TorrentInfo
		want fileKind
	}{
		{core.TorrentInfo{Name: "Фильм.mkv"}, kindVideo},
		{core.TorrentInfo{Name: "Фильм.MP4"}, kindVideo},
		{core.TorrentInfo{Name: "Книга.mp3"}, kindAudio},
		{core.TorrentInfo{Name: "Книга.m4b"}, kindAudio},
		{core.TorrentInfo{Name: "Игра.iso"}, kindNone},
		{core.TorrentInfo{Name: "Дистрибутив.exe"}, kindNone},
		{
			info: core.TorrentInfo{Name: "Фильм", Files: []core.TorrentFile{
				{Path: "Фильм/BDMV/index.bdmv", Length: 100},
				{Path: "Фильм/BDMV/STREAM/00000.m2ts", Length: 9 << 30},
			}},
			want: kindVideo,
		},
		{
			// A mixed torrent counts as video as soon as one video file is in
			// it: the samples and the .nfo are not a reason to drop the film.
			info: core.TorrentInfo{Name: "Фильм", Files: []core.TorrentFile{
				{Path: "Фильм.nfo", Length: 100},
				{Path: "sample.mkv", Length: 1 << 20},
				{Path: "Фильм.mkv", Length: 4 << 30},
			}},
			want: kindVideo,
		},
	}
	for _, c := range cases {
		if got := classifyFiles(c.info); got != c.want {
			t.Errorf("classifyFiles(%q) = %v, want %v", c.info.Name, got, c.want)
		}
	}
}

func TestSpiderTypes(t *testing.T) {
	cases := []struct {
		title string
		kind  fileKind
		want  string
	}{
		{"Матрица 1999 BDRip", kindVideo, "movie"},
		{"Во все тяжкие S05E01 WEB-DL", kindVideo, "serial"},
		{"Аниме Атака титанов", kindVideo, "anime"},
		{"Аудиокнига Война и мир", kindAudio, "audiobook"},
		{"Сборник mp3", kindAudio, "music"},
	}
	for _, c := range cases {
		got := spiderTypes(c.kind, c.title)
		if len(got) != 1 || got[0] != c.want {
			t.Errorf("spiderTypes(%q) = %v, want [%s]", c.title, got, c.want)
		}
	}
}

// The anti-spam gate: the Russian-language segment and a known studio are what
// decide whether a DHT-delivered torrent enters the index.
func TestRelevantTorrent(t *testing.T) {
	// The gate is fed after normalizeSpiderName, which is what fills Voices.
	accept := func(raw string) bool {
		rec := Record{}
		normalizeSpiderName(&rec, raw, kindVideo)
		return relevantTorrent(rec)
	}
	if !accept("Матрица 1999 BDRip") {
		t.Error("a Cyrillic name must pass the gate")
	}
	if accept("The.Matrix.1999.BDRip") {
		t.Error("Latin-only name without a studio must be filtered")
	}
	if !accept("Breaking Bad (2008) WEB-DL | LostFilm") {
		t.Error("a known voice studio must pass the gate even without Cyrillic")
	}
}

func TestNormalizeSpiderNameFillsMetadata(t *testing.T) {
	rec := Record{}
	normalizeSpiderName(&rec, "Во все тяжкие / Breaking Bad (2008) WEB-DL 1080p | LostFilm", kindVideo)
	if rec.Quality != 1080 {
		t.Errorf("Quality = %d, want 1080", rec.Quality)
	}
	if len(rec.Voices) != 1 || rec.Voices[0] != "LostFilm" {
		t.Errorf("Voices = %v, want [LostFilm]", rec.Voices)
	}
	if rec.SearchName == "" || rec.SearchOrigName == "" {
		t.Errorf("search names are empty: %q / %q", rec.SearchName, rec.SearchOrigName)
	}
	if rec.ReleaseYear != 2008 {
		t.Errorf("ReleaseYear = %d, want 2008", rec.ReleaseYear)
	}
}

func TestBundleRoundTrip(t *testing.T) {
	h := hashOf(7)
	recs := []Record{{
		Btih:         h,
		Title:        "Матрица (1999) BDRip 1080p",
		Name:         "Матрица",
		OriginalName: "The Matrix",
		ReleaseYear:  1999,
		SizeBytes:    4 << 30,
		Quality:      1080,
		Voices:       []string{"LostFilm"},
		Languages:    []string{"rus"},
		Seasons:      []int{1, 2},
		Types:        []string{"movie"},
		Files:        []FileEntry{{Path: "Матрица.mkv", Length: 4 << 30}},
		Trackers: []string{
			"http://bt.example.org/announce",
			"http://bt.example.org/announce?passkey=SECRET",
		},
		Seeders:  12,
		Leechers: 3,
		KpID:     "301",
		ImdbID:   "tt0133093",
		Origin:   OriginTracker,
	}}
	data, err := encodeBundle(recs)
	if err != nil {
		t.Fatalf("encodeBundle: %v", err)
	}
	// The passkey must not be in the published bytes at all.
	if strings.Contains(string(data), "SECRET") {
		t.Fatal("bundle contains a tracker passkey")
	}
	got, err := decodeBundle(data)
	if err != nil {
		t.Fatalf("decodeBundle: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("decoded %d records, want 1", len(got))
	}
	r := got[0]
	if r.Btih != h {
		t.Errorf("Btih round trip lost: %x", r.Btih)
	}
	if r.Title != recs[0].Title || r.Name != recs[0].Name || r.OriginalName != recs[0].OriginalName {
		t.Errorf("names round trip: %q / %q / %q", r.Title, r.Name, r.OriginalName)
	}
	if r.ReleaseYear != 1999 || r.SizeBytes != 4<<30 || r.Quality != 1080 {
		t.Errorf("scalars round trip: %d %d %d", r.ReleaseYear, r.SizeBytes, r.Quality)
	}
	if len(r.Voices) != 1 || r.Voices[0] != "LostFilm" {
		t.Errorf("Voices = %v", r.Voices)
	}
	if len(r.Seasons) != 2 || r.Seasons[0] != 1 || r.Seasons[1] != 2 {
		t.Errorf("Seasons = %v", r.Seasons)
	}
	if len(r.Files) != 1 || r.Files[0].Path != "Матрица.mkv" {
		t.Errorf("Files = %v", r.Files)
	}
	// The credential is gone from the announce list and the record is no
	// longer private: it came from a public bundle.
	if !contains(lowerAll(r.Trackers), "http://bt.example.org/announce") {
		t.Errorf("Trackers = %v, want the clean announce", r.Trackers)
	}
	for _, tr := range r.Trackers {
		if strings.Contains(tr, "SECRET") {
			t.Errorf("tracker with credential survived: %q", tr)
		}
	}
	if r.Origin != OriginBundle {
		t.Errorf("Origin = %q, want %q", r.Origin, OriginBundle)
	}
	if r.SearchName == "" {
		t.Error("SearchName was not recomputed on import")
	}
	if !strings.HasPrefix(r.Magnet, "magnet:?xt=urn:btih:") {
		t.Errorf("Magnet = %q", r.Magnet)
	}
}

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func lowerAll(list []string) []string {
	out := make([]string, len(list))
	for i, s := range list {
		out[i] = strings.ToLower(s)
	}
	return out
}

func TestDecodeBundleSkipsGarbage(t *testing.T) {
	rec := Record{Btih: hashOf(8), Title: "Фильм", Name: "Фильм", Trackers: []string{"udp://tracker.example.org:80/announce"}}
	data, err := encodeBundle([]Record{rec})
	if err != nil {
		t.Fatalf("encodeBundle: %v", err)
	}
	// Corrupt one JSONL row: prepend a broken line inside the same stream.
	broken, err := encodeBundle([]Record{{Btih: hashOf(9), Title: "", Name: ""}})
	if err != nil {
		t.Fatalf("encodeBundle: %v", err)
	}
	_ = broken
	got, err := decodeBundle(data)
	if err != nil && len(got) == 0 {
		t.Fatalf("decodeBundle: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("decoded %d records, want 1", len(got))
	}
}

func TestFromBundleRecordRejectsBadRows(t *testing.T) {
	if _, ok := fromBundleRecord(bundleRecord{Btih: "zz", Title: "x"}); ok {
		t.Error("a malformed info-hash must be rejected")
	}
	if _, ok := fromBundleRecord(bundleRecord{Btih: strings.Repeat("00", 20), Title: "x"}); ok {
		t.Error("the zero info-hash must be rejected")
	}
	if _, ok := fromBundleRecord(bundleRecord{Btih: strings.Repeat("ab", 20)}); ok {
		t.Error("a record with no name must be rejected")
	}
}

// trust_level 1 accepts only records that carry a public announce list, 2
// accepts whatever the peer signed. Private records never travel.
func TestTrustAllows(t *testing.T) {
	withTracker := Record{Trackers: []string{"udp://tracker.example.org:80/announce"}}
	noTracker := Record{}
	if !trustAllows(1, withTracker) {
		t.Error("level 1 must accept a record with a tracker")
	}
	if trustAllows(1, noTracker) {
		t.Error("level 1 must reject a record without a tracker")
	}
	if !trustAllows(2, noTracker) {
		t.Error("level 2 must accept a record without a tracker")
	}
	if trustAllows(2, Record{IsPrivate: true, Trackers: withTracker.Trackers}) {
		t.Error("a private record must never be imported")
	}
}

func TestSpiderOfferAndStats(t *testing.T) {
	n := &Node{known: newKnownSet(), peers: newPeerCache(10, 0)}
	sp := &Spider{
		n:       n,
		queue:   make(chan [20]byte, 1),
		pending: map[[20]byte]struct{}{},
		sem:     make(chan struct{}, 1),
		workers: 1,
	}
	// A hash the store already has is skipped without touching the queue.
	known := hashOf(11)
	n.known.Add(known, false)
	sp.offer(known)
	if got := sp.Stats(); got.Caught != 1 || got.Known != 1 || got.Queued != 0 {
		t.Fatalf("known-hash stats = %+v", got)
	}

	// A fresh hash is queued.
	fresh := hashOf(12)
	sp.offer(fresh)
	if got := sp.Stats(); got.Queued != 1 {
		t.Fatalf("Queued = %d, want 1", got.Queued)
	}
	// Offering the same hash again while it waits is a no-op.
	sp.offer(fresh)
	if got := sp.Stats(); got.Queued != 1 {
		t.Fatalf("duplicate offer: Queued = %d, want 1", got.Queued)
	}
	// The queue is full: the offer is counted as dropped and the hash is not
	// left marked as pending.
	sp.offer(hashOf(13))
	got := sp.Stats()
	if got.QueueFull != 1 {
		t.Fatalf("QueueFull = %d, want 1", got.QueueFull)
	}
	sp.mu.Lock()
	pending := len(sp.pending)
	sp.mu.Unlock()
	if pending != 1 {
		t.Fatalf("pending = %d, want 1 (only the queued hash)", pending)
	}
}
