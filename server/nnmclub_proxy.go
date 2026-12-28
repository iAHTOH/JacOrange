package server

import (
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// NNMClub tracker announce URLs embed the account passkey. The passkey must
// never be published in a magnet (API, Torznab, federation); instead Lampa's
// magnets point at this local proxy, and the server adds the passkey while
// forwarding TorrServer's announce to the tracker.
const (
	NNMClubPasskeyEnv   = "JACORANGE_NNMCLUB_PASSKEY"
	nnmclubAnnouncePath = "/tracker/nnmclub/announce"
)

// nnmclubAnnounceBase is a variable so tests can point the proxy at a stub.
var nnmclubAnnounceBase = "http://bt.searchtor.to"

var nnmclubProxyClient = &http.Client{Timeout: 12 * time.Second}

func (s *Server) nnmclubPasskey() string {
	return strings.TrimSpace(os.Getenv(NNMClubPasskeyEnv))
}

func (s *Server) handleNNMClubAnnounce(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if !s.isLocalRequest(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	passkey := s.nnmclubPasskey()
	if passkey == "" {
		http.Error(w, "nnmclub passkey is not configured", http.StatusNotFound)
		return
	}
	rawQuery := strings.TrimSpace(r.URL.RawQuery)
	if rawQuery == "" || !strings.Contains(rawQuery, "info_hash=") {
		http.Error(w, "bad announce request", http.StatusBadRequest)
		return
	}
	target, err := url.Parse(strings.TrimRight(nnmclubAnnounceBase, "/") + "/" + url.PathEscape(passkey) + "/announce")
	if err != nil || target.Host == "" {
		http.Error(w, "bad tracker url", http.StatusBadGateway)
		return
	}
	// Preserve TorrServer's raw query byte-for-byte: info_hash carries raw
	// 20-byte percent-encoding and some trackers reject re-encoded values.
	target.RawQuery = rawQuery

	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, target.String(), nil)
	if err != nil {
		http.Error(w, "bad announce request", http.StatusBadGateway)
		return
	}
	if ua := strings.TrimSpace(r.Header.Get("User-Agent")); ua != "" {
		req.Header.Set("User-Agent", ua)
	} else {
		req.Header.Set("User-Agent", "JacOrange/2.0")
	}
	resp, err := nnmclubProxyClient.Do(req)
	if err != nil {
		// Do not log target.String(): it contains the account passkey.
		log.Printf("nnmclub-proxy: announce failed: %v", err)
		http.Error(w, "nnmclub announce failed", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		log.Printf("nnmclub-proxy: read announce failed: %v", err)
		http.Error(w, "nnmclub announce read failed", http.StatusBadGateway)
		return
	}
	ct := strings.TrimSpace(resp.Header.Get("Content-Type"))
	if ct == "" {
		ct = "text/plain; charset=utf-8"
	}
	w.Header().Set("Content-Type", ct)
	w.WriteHeader(resp.StatusCode)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

// coreAnnounceHost mirrors core.AnnounceHost without importing it just for a
// one-line helper; keep URL parsing local to the proxy.
func coreAnnounceHost(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

func isNNMClubHost(host string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	for _, suffix := range []string{
		"searchtor.to",
		"nnm-club.cc",
		"nnm-club.ru",
		"nnm-club.me",
		"nnm-club.to",
		"nnm-club.name",
		"nnm-club.tv",
		"nnm-club.info",
		"nnmclub.to",
	} {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return true
		}
	}
	return false
}
