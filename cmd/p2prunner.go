package main

import (
	"context"
	"sync"
	"time"

	"jacorange/app"
	"jacorange/internal/p2p"
	"jacorange/pgdb"
	"jacorange/server"
)

// p2pAction is what the runner has to do with the node when a config arrives.
type p2pAction int

const (
	p2pNoop p2pAction = iota
	p2pStart
	p2pStop
	p2pRestart
)

// decideP2P is the whole lifecycle policy, kept as a pure function so it can be
// tested without a database and without a UDP socket: the node exists exactly
// while both switches are on, and it is rebuilt only when a setting it read at
// construction actually changed.
func decideP2P(running bool, applied app.P2PSettings, cfg app.Config) p2pAction {
	want := cfg.P2P.Enable
	switch {
	case !want && running:
		return p2pStop
	case !want:
		return p2pNoop
	case !running:
		return p2pStart
	case !applied.Same(cfg.P2P.Effective()):
		return p2pRestart
	default:
		return p2pNoop
	}
}

// p2pRunner owns the P2P node for the life of the process.
//
// The node is built at startup and reconciled on every config reload: the
// settings page lets the operator flip p2p.enable without restarting jacorange, so
// a reload has to bring the node up, take it down, or rebuild it — the node
// reads its settings once, in p2p.New.
type p2pRunner struct {
	parent context.Context
	db     *pgdb.DB
	srv    *server.Server
	logf   func(string, ...any)

	mu      sync.Mutex
	node    *p2p.Node
	cancel  context.CancelFunc
	done    chan struct{}
	applied app.P2PSettings // effective settings of the running node
	stopped bool
}

func newP2PRunner(parent context.Context, db *pgdb.DB, srv *server.Server, logf func(string, ...any)) *p2pRunner {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &p2pRunner{parent: parent, db: db, srv: srv, logf: logf}
}

// Apply reconciles the running node with cfg. Safe to call on every reload: a
// rewrite of init.yaml with the same p2p values leaves the node alone.
func (r *p2pRunner) Apply(cfg app.Config) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped {
		return
	}
	if r.parent != nil && r.parent.Err() != nil {
		r.stopLocked()
		return
	}
	switch decideP2P(r.node != nil, r.applied, cfg) {
	case p2pNoop:
		return
	case p2pStop:
		r.stopLocked()
		r.logf("p2p: узел остановлен (p2p.enable выключен)")
	case p2pRestart:
		r.stopLocked()
		r.logf("p2p: настройки узла изменились — перезапуск")
		r.startLocked(cfg)
	case p2pStart:
		r.startLocked(cfg)
	}
}

// Running reports whether a node is up (used by tests and diagnostics).
func (r *p2pRunner) Running() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.node != nil
}

// Stop shuts the runner down permanently and waits for the node goroutine to
// finish. Safe to call more than once and from the OTA restart hook.
func (r *p2pRunner) Stop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stopped = true
	r.stopLocked()
}

func (r *p2pRunner) startLocked(cfg app.Config) {
	if r.stopped || (r.parent != nil && r.parent.Err() != nil) {
		return
	}
	pdb := r.db
	if pdb == nil {
		r.srv.SetP2PError("p2p store is not initialised")
		r.logf("p2p: отключён — хранилище не инициализировано")
		return
	}
	eff := cfg.P2P.Effective()
	node, err := p2p.New(p2p.Config{Settings: eff, Store: pdb, Logf: r.logf})
	if err != nil {
		r.srv.SetP2PError(err.Error())
		r.logf("p2p: %v — узел не запущен", err)
		return
	}
	r.srv.SetP2PError("")
	ctx, cancel := context.WithCancel(r.parent)
	done := make(chan struct{})
	r.node, r.cancel, r.done, r.applied = node, cancel, done, eff

	// Живой адрес узла подставляется в x.pe= магнитов, которые получает
	// Lampa: один работающий узел в сваре — это то, что делает magnet
	// скачиваемым при заблокированных трекерах.
	pdb.SetPeerHint(node.ExternalAddrString)
	r.srv.SetP2P(node)
	go func() {
		node.Run(ctx)
		_ = node.Close()
		close(done)
	}()
	r.logf("p2p: узел запущен (порт %d, публичный ключ %s)", eff.ListenPort, node.Key().PublicHex()[:16])
}

// stopLocked cancels the node and waits for it to release the socket: a
// restart binds the same UDP port right afterwards, and a socket still held
// would fail the bind.
func (r *p2pRunner) stopLocked() {
	if r.node == nil {
		return
	}
	if r.db != nil {
		r.db.SetPeerHint(nil)
	}
	r.srv.SetP2P(nil)
	r.cancel()
	select {
	case <-r.done:
	case <-time.After(30 * time.Second):
		r.logf("p2p: узел не завершился за 30 с — порт может остаться занятым")
	}
	r.node, r.cancel, r.done = nil, nil, nil
	r.applied = app.P2PSettings{}
}
