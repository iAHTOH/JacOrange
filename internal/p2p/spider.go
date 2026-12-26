package p2p

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"

	"jacorange/core"
	"jacorange/storage"
)

// SpiderStats is the counter block /admin/p2p/status shows. Every stage of the
// pipeline has a number so an operator can tell an empty DHT (nothing caught)
// from a filter that is too strict (caught but filtered) from a swarm that has
// no metadata (caught, then failed).
type SpiderStats struct {
	Workers       int   `json:"workers"`
	MaxConcurrent int   `json:"max_concurrent_meta"`
	TimeoutSec    int   `json:"meta_timeout_sec"`
	Queued        int   `json:"queued"`
	Caught        int64 `json:"caught"`
	Known         int64 `json:"known_skipped"`
	Private       int64 `json:"private_skipped"`
	Filtered      int64 `json:"filtered"`
	Failed        int64 `json:"failed"`
	Stored        int64 `json:"stored"`
	QueueFull     int64 `json:"queue_full"`
}

// Spider is the ut_metadata side of the engine: it takes the info-hashes the
// DHT named, asks the swarm for the info dictionary only, filters the result
// and writes what survives to the store in batches.
type Spider struct {
	n *Node

	queue   chan [20]byte
	pending map[[20]byte]struct{}
	mu      sync.Mutex

	sem     chan struct{}
	workers int

	caught    atomic.Int64
	knownSkip atomic.Int64
	privSkip  atomic.Int64
	filtered  atomic.Int64
	failed    atomic.Int64
	stored    atomic.Int64
	queueFull atomic.Int64
}

func newSpider(n *Node) *Spider {
	cfg := n.cfg.Settings.Spider
	return &Spider{
		n:       n,
		queue:   make(chan [20]byte, cfg.QueueLen()),
		pending: make(map[[20]byte]struct{}),
		sem:     make(chan struct{}, cfg.Concurrent()),
		workers: cfg.WorkersOr(),
	}
}

// offer hands a hash seen in DHT traffic to the spider. It never blocks: the
// DHT hook runs on the server's query path and must stay cheap, so a full queue
// or a hash already waiting counts as a drop, not as back-pressure.
func (s *Spider) offer(hash [20]byte) {
	if s == nil {
		return
	}
	s.caught.Add(1)
	if s.n.known.Has(hash) {
		s.knownSkip.Add(1)
		return
	}
	s.mu.Lock()
	if _, busy := s.pending[hash]; busy {
		s.mu.Unlock()
		return
	}
	s.pending[hash] = struct{}{}
	s.mu.Unlock()
	select {
	case s.queue <- hash:
	default:
		s.queueFull.Add(1)
		s.mu.Lock()
		delete(s.pending, hash)
		s.mu.Unlock()
	}
}

func (s *Spider) Stats() SpiderStats {
	cfg := s.n.cfg.Settings.Spider
	return SpiderStats{
		Workers:       cfg.WorkersOr(),
		MaxConcurrent: cfg.Concurrent(),
		TimeoutSec:    int(cfg.MetaTimeout().Seconds()),
		Queued:        len(s.queue),
		Caught:        s.caught.Load(),
		Known:         s.knownSkip.Load(),
		Private:       s.privSkip.Load(),
		Filtered:      s.filtered.Load(),
		Failed:        s.failed.Load(),
		Stored:        s.stored.Load(),
		QueueFull:     s.queueFull.Load(),
	}
}

// Run starts the worker pool and the batch writer and blocks until ctx ends.
func (s *Spider) Run(ctx context.Context) {
	records := make(chan Record, 256)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		s.writeLoop(ctx, records)
	}()
	var workers sync.WaitGroup
	for i := 0; i < s.workers; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			s.worker(ctx, records)
		}()
	}
	<-ctx.Done()
	workers.Wait()
	close(records)
	wg.Wait()
}

func (s *Spider) worker(ctx context.Context, out chan<- Record) {
	for {
		select {
		case <-ctx.Done():
			return
		case hash := <-s.queue:
			s.resolve(ctx, hash, out)
			s.mu.Lock()
			delete(s.pending, hash)
			s.mu.Unlock()
		}
	}
}

// resolve fetches one info dictionary, applies the anti-spam filter and passes
// what survives to the batch writer.
func (s *Spider) resolve(ctx context.Context, hash [20]byte, out chan<- Record) {
	if s.n.known.Has(hash) {
		s.knownSkip.Add(1)
		return
	}
	if s.n.known.Private(hash) {
		s.privSkip.Add(1)
		return
	}
	// The RAM knownSet is loaded at startup; tracker parsers write new rows
	// directly to the store while we run. Check the live index via the same
	// FindByBTIH method every other consumer uses before paying for metadata.
	if found, err := s.n.cfg.Store.FindByBTIH(ctx, hash); err == nil && len(found) > 0 {
		s.knownSkip.Add(1)
		s.n.known.Add(hash, detailsPrivate(found))
		return
	}
	select {
	case s.sem <- struct{}{}:
		defer func() { <-s.sem }()
	case <-ctx.Done():
		return
	}
	infoBytes, ok := s.fetchInfo(ctx, hash)
	if !ok {
		s.failed.Add(1)
		return
	}
	info, err := core.InfoFromBytes(infoBytes)
	if err != nil {
		s.failed.Add(1)
		return
	}
	if info.Private {
		s.privSkip.Add(1)
		return
	}
	kind := classifyFiles(info)
	if kind == kindNone {
		s.filtered.Add(1)
		return
	}
	rec := Record{
		Btih:      hash,
		SizeBytes: info.TotalLength(),
		Origin:    OriginSpider,
		IsPrivate: false,
	}
	for _, f := range info.Files {
		rec.Files = append(rec.Files, FileEntry{Path: f.Path, Length: f.Length})
	}
	normalizeSpiderName(&rec, info.Name, kind)
	if !relevantTorrent(rec) {
		s.filtered.Add(1)
		return
	}
	rec.Magnet = core.BuildMagnet(core.EncodeBTIH(hash), rec.Title, nil, nil)
	select {
	case out <- rec:
	case <-ctx.Done():
	}
}

func detailsPrivate(recs []storage.TorrentDetails) bool {
	for _, rec := range recs {
		switch v := rec["is_private"].(type) {
		case bool:
			if v {
				return true
			}
		case string:
			if strings.EqualFold(strings.TrimSpace(v), "true") || strings.TrimSpace(v) == "1" {
				return true
			}
		}
	}
	return false
}

// fetchInfo is the ut_metadata request: the info dictionary of one torrent,
// with no piece of payload downloaded. Peers come from two places — the peer
// cache (what other nodes announced to us) and a short get_peers traversal —
// so a fresh hash is resolved even before anyone announced to this node.
func (s *Spider) fetchInfo(ctx context.Context, hash [20]byte) ([]byte, bool) {
	tctx, cancel := context.WithTimeout(ctx, s.n.cfg.Settings.Spider.MetaTimeout())
	defer cancel()

	t, _ := s.n.client.AddTorrentInfoHash(metainfo.Hash(hash))
	defer t.Drop()
	t.DisallowDataDownload()
	t.SetMaxEstablishedConns(50)
	s.feedPeers(t, hash)

	// The traversal runs for as long as the metadata wait: peers that show up
	// late are still worth handing to the client.
	stop := s.n.streamPeers(tctx, t, hash)
	defer stop()

	select {
	case <-tctx.Done():
		return nil, false
	case <-t.GotInfo():
	}
	mi := t.Metainfo()
	if len(mi.InfoBytes) == 0 {
		return nil, false
	}
	return append([]byte(nil), mi.InfoBytes...), true
}

func (s *Spider) feedPeers(t *torrent.Torrent, hash [20]byte) {
	addrs := s.n.peers.Get(hash)
	if len(addrs) == 0 {
		return
	}
	peers := make([]torrent.PeerInfo, 0, len(addrs))
	for _, a := range addrs {
		peers = append(peers, torrent.PeerInfo{Addr: a, Source: torrent.PeerSourceDhtGetPeers})
	}
	t.AddPeers(peers)
}

// writeLoop batches records: whichever comes first, 50 of them or 5 seconds of
// quiet. Writing one row per DHT event would be a thousand transactions a
// minute, which is exactly what the store must not see.
func (s *Spider) writeLoop(ctx context.Context, in <-chan Record) {
	const (
		batchSize  = 50
		flushEvery = 5 * time.Second
	)
	batch := make([]Record, 0, batchSize)
	flush := func() {
		if len(batch) == 0 {
			return
		}
		res, err := s.n.cfg.Store.UpsertRecords(batch)
		if err != nil {
			s.n.logf("p2p: spider store: %v", err)
			batch = batch[:0]
			return
		}
		for _, rec := range batch {
			s.n.known.Add(rec.Btih, rec.IsPrivate)
		}
		s.stored.Add(int64(res.Inserted))
		batch = batch[:0]
	}
	ticker := time.NewTicker(flushEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			flush()
			return
		case rec, ok := <-in:
			if !ok {
				flush()
				return
			}
			batch = append(batch, rec)
			if len(batch) >= batchSize {
				flush()
			}
		case <-ticker.C:
			flush()
		}
	}
}
