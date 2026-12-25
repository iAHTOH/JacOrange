package server

import (
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"jacorange/internal/p2p"
)

// p2pView is the JSON shape of a federation subscription. p2p.Peer holds a
// [32]byte key, which encoding/json would render as an array of numbers.
type p2pView struct {
	PublicKey  string `json:"public_key"`
	Name       string `json:"name"`
	Addr       string `json:"addr"`
	Seq        int64  `json:"seq"`
	LastSeen   string `json:"last_seen"`
	ValidUntil string `json:"valid_until"`
	Active     bool   `json:"active"`
	TrustLevel int    `json:"trust_level"`
}

// SetP2P attaches the running P2P node. Nil means the engine is off: the admin
// endpoints answer with enabled:false instead of 404, so the settings page can
// render the state rather than a broken button.
func (s *Server) SetP2P(n *p2p.Node) {
	s.p2pMu.Lock()
	s.p2p = n
	s.p2pMu.Unlock()
}

// SetP2PError records why the engine is not up. The status endpoint shows it
// instead of the bare "engine did not start, see the log": a bind failure or a
// rejected key is exactly what the operator needs to see on the settings page.
// An empty string clears it.
func (s *Server) SetP2PError(msg string) {
	s.p2pMu.Lock()
	s.p2pErr = msg
	s.p2pMu.Unlock()
}

func (s *Server) p2pNode() *p2p.Node {
	s.p2pMu.RLock()
	n := s.p2p
	s.p2pMu.RUnlock()
	return n
}

// handleAdminP2PStatus reports the live state of the engine: known hashes, peer
// cache size, inbound query counter, published bundles and subscriptions.
func (s *Server) handleAdminP2PStatus(w http.ResponseWriter, r *http.Request) {
	if !s.isLocalOrAuthed(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{"badip": true})
		return
	}
	node := s.p2pNode()
	if node == nil {
		writeJSON(w, http.StatusOK, map[string]any{"enabled": false, "reason": s.p2pDisabledReason()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"enabled": true, "status": node.Status()})
}

// p2pDisabledReason tells the operator why there is no node instead of just
// "off": the engine needs both p2p.enable and postgres.enable.
func (s *Server) p2pDisabledReason() string {
	cfg := s.GetConfig()
	switch {
	case !cfg.P2P.Enable:
		return "p2p.enable is false"
	case !cfg.Postgres.Enable:
		return "p2p requires postgres.enable: only the PostgreSQL store can hold a torrent no tracker knows (internal/p2p)"
	default:
		s.p2pMu.RLock()
		msg := s.p2pErr
		s.p2pMu.RUnlock()
		if msg != "" {
			return "engine did not start: " + msg
		}
		return "engine did not start, see the log"
	}
}

// handleAdminP2PPortCheck asks the DHT how it sees this node and reports
// whether the announced port is the listening one. A GET request is accepted
// too — the page may drive it with a plain link — but only POST is answered
// when the check is expensive enough to be triggered by a button.
func (s *Server) handleAdminP2PPortCheck(w http.ResponseWriter, r *http.Request) {
	if !s.isLocalOrAuthed(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{"badip": true})
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "POST only"})
		return
	}
	node := s.p2pNode()
	if node == nil {
		writeJSON(w, http.StatusOK, map[string]any{"enabled": false, "reason": s.p2pDisabledReason()})
		return
	}
	// The check can take up to 20 seconds; the HTTP server has no write
	// timeout, and the response is what the button shows.
	writeJSON(w, http.StatusOK, map[string]any{"enabled": true, "port": node.CheckPort(r.Context())})
}

// handleAdminP2PPeers lists and edits the federation subscriptions. GET returns
// the table, POST upserts one entry (add or change trust/active) and POST with
// remove=true deletes it.
func (s *Server) handleAdminP2PPeers(w http.ResponseWriter, r *http.Request) {
	if !s.isLocalOrAuthed(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{"badip": true})
		return
	}
	node := s.p2pNode()
	if node == nil {
		writeJSON(w, http.StatusOK, map[string]any{"enabled": false, "peers": []p2pView{}})
		return
	}
	store := node.Store()
	switch r.Method {
	case http.MethodDelete:
		// DELETE /admin/p2p/peers?public_key=<hex> — the REST-shaped way out
		// of a subscription, next to the POST {"remove":true} form.
		key, ok := parsePeerKey(r.URL.Query().Get("public_key"))
		if !ok {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "public_key must be 32 bytes of hex"})
			return
		}
		if err := store.DeletePeer(key[:]); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case http.MethodGet:
		peers, err := store.Peers(500)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		views := make([]p2pView, 0, len(peers))
		for _, p := range peers {
			views = append(views, toP2PView(p))
		}
		sort.Slice(views, func(i, j int) bool { return views[i].PublicKey < views[j].PublicKey })
		writeJSON(w, http.StatusOK, map[string]any{"enabled": true, "peers": views})
	case http.MethodPost:
		defer r.Body.Close()
		body, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		var req struct {
			PublicKey  string `json:"public_key"`
			Name       string `json:"name"`
			TrustLevel int    `json:"trust_level"`
			Active     *bool  `json:"active"`
			Remove     bool   `json:"remove"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid JSON: " + err.Error()})
			return
		}
		key, ok := parsePeerKey(req.PublicKey)
		if !ok {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "public_key must be 32 bytes of hex"})
			return
		}
		if req.Remove {
			if err := store.DeletePeer(key[:]); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
			return
		}
		trust := req.TrustLevel
		if trust < 1 {
			trust = 1
		}
		if trust > 2 {
			trust = 2
		}
		now := time.Now().UTC()
		peer := p2p.Peer{
			PublicKey:  [32]byte(key),
			Name:       strings.TrimSpace(req.Name),
			Active:     req.Active == nil || *req.Active,
			TrustLevel: trust,
			LastSeen:   now,
			ValidUntil: now.Add(24 * time.Hour),
		}
		// An update that only changes the trust level must not wipe the name
		// the operator gave the peer, nor its cursor.
		if existing, ok := findPeer(store, peer.PublicKey); ok {
			if peer.Name == "" {
				peer.Name = existing.Name
			}
			peer.Seq = existing.Seq
			peer.Addr = existing.Addr
		}
		if peer.Name == "" {
			peer.Name = "peer:" + hex.EncodeToString(key[:4])
		}
		if err := store.UpsertPeer(peer); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "peer": toP2PView(peer)})
	default:
		w.Header().Set("Allow", "GET, POST, DELETE")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "GET, POST or DELETE"})
	}
}

func toP2PView(p p2p.Peer) p2pView {
	v := p2pView{
		PublicKey:  hex.EncodeToString(p.PublicKey[:]),
		Name:       p.Name,
		Addr:       p.Addr,
		Seq:        p.Seq,
		Active:     p.Active,
		TrustLevel: p.TrustLevel,
	}
	if !p.LastSeen.IsZero() {
		v.LastSeen = p.LastSeen.UTC().Format(time.RFC3339)
	}
	if !p.ValidUntil.IsZero() {
		v.ValidUntil = p.ValidUntil.UTC().Format(time.RFC3339)
	}
	return v
}

// findPeer looks a subscription up by its public key.
func findPeer(store p2p.Store, key [32]byte) (p2p.Peer, bool) {
	peers, err := store.Peers(0)
	if err != nil {
		return p2p.Peer{}, false
	}
	for _, p := range peers {
		if p.PublicKey == key {
			return p, true
		}
	}
	return p2p.Peer{}, false
}

// parsePeerKey accepts the hex public key an operator pastes from another
// node's settings page.
func parsePeerKey(raw string) ([32]byte, bool) {
	var out [32]byte
	b, err := hex.DecodeString(strings.TrimSpace(strings.ToLower(raw)))
	if err != nil || len(b) != 32 {
		return out, false
	}
	copy(out[:], b)
	return out, true
}
