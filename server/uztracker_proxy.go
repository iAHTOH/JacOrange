package server

import (
	"context"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"jacorange/core"
	"jacorange/storage"
)

const uzTrackerAnnouncePath = "/tracker/uztracker/announce"

var uzTrackerProxyClient = &http.Client{Timeout: 12 * time.Second}

// trackerNameHas reports whether a comma-separated merged tracker field has
// the given tracker.
func trackerNameHas(names, want string) bool {
	for _, raw := range strings.Split(names, ",") {
		if strings.EqualFold(strings.TrimSpace(raw), want) {
			return true
		}
	}
	return false
}

// findRawUzTrackerAnnounce returns the stored UzTracker announce URL with the
// account passkey for an info-hash. The passkey lives in the raw DB record and
// is used only server-side (proxy announce and dead-filter probe); it is never
// written into a magnet handed to a client.
func (s *Server) findRawUzTrackerAnnounce(ctx context.Context, hash [20]byte) (string, bool) {
	if s.DB == nil {
		return "", false
	}
	domain := core.DomainFromHost(s.GetConfig().UzTracker.Host)
	if domain == "" {
		return "", false
	}
	rows, err := s.DB.FindByBTIH(ctx, hash)
	if err != nil {
		return "", false
	}
	for _, row := range rows {
		if !trackerNameHas(asString(row["trackerName"]), "uztracker") {
			continue
		}
		_, _, trackers := core.ParseMagnet(asString(row["magnet"]))
		for _, tr := range trackers {
			u, err := url.Parse(strings.TrimSpace(tr))
			if err != nil {
				continue
			}
			host := strings.ToLower(u.Hostname())
			if host != domain && !strings.HasSuffix(host, "."+domain) {
				continue
			}
			if strings.TrimSpace(u.Query().Get("uk")) != "" {
				return tr, true
			}
		}
	}
	return "", false
}

// handleUzTrackerAnnounce proxies TorrServer's announce to UzTracker with the
// account passkey kept server-side. It is reachable only from local/private
// addresses (the TorrServer container on the same host).
func (s *Server) handleUzTrackerAnnounce(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if !s.isLocalRequest(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	rawInfoHash := r.URL.Query().Get("info_hash")
	if len(rawInfoHash) != 20 {
		http.Error(w, "bad info_hash", http.StatusBadRequest)
		return
	}
	var hash [20]byte
	copy(hash[:], []byte(rawInfoHash))
	rawTracker, ok := s.findRawUzTrackerAnnounce(r.Context(), hash)
	if !ok {
		http.Error(w, "torrent not found", http.StatusNotFound)
		return
	}
	target, err := url.Parse(rawTracker)
	if err != nil || target.Scheme == "" || target.Host == "" {
		http.Error(w, "bad tracker url", http.StatusBadGateway)
		return
	}
	// Preserve TorrServer's raw query byte-for-byte (info_hash percent-encoding
	// matters) and add the account passkey from the stored announce.
	parts := make([]string, 0, 4)
	if q := strings.TrimSpace(r.URL.RawQuery); q != "" {
		parts = append(parts, q)
	}
	orig := target.Query()
	for k, vals := range orig {
		if strings.EqualFold(k, "uk") {
			continue
		}
		for _, v := range vals {
			parts = append(parts, url.QueryEscape(k)+"="+url.QueryEscape(v))
		}
	}
	if pass := strings.TrimSpace(orig.Get("uk")); pass != "" {
		parts = append(parts, "uk="+url.QueryEscape(pass))
	}
	target.RawQuery = strings.Join(parts, "&")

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
	resp, err := uzTrackerProxyClient.Do(req)
	if err != nil {
		log.Printf("uztracker-proxy: announce %x failed: %v", hash, err)
		http.Error(w, "uztracker announce failed", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		log.Printf("uztracker-proxy: read announce %x failed: %v", hash, err)
		http.Error(w, "uztracker announce read failed", http.StatusBadGateway)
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

// lampaMagnet appends the local announce proxy to a Lampa-facing magnet so
// TorrServer can get peers without ever seeing the account passkey. Other
// endpoints keep the clean public magnet as before.
func (s *Server) lampaMagnet(r *http.Request, item storage.TorrentDetails) string {
	magnet := strings.TrimSpace(asString(item["magnet"]))
	if magnet == "" {
		return magnet
	}
	base := strings.TrimRight(requestBaseURL(r), "/")
	if base == "" {
		return magnet
	}
	addProxy := func(path string) {
		proxy := base + path
		if strings.Contains(magnet, url.QueryEscape(proxy)) || strings.Contains(magnet, proxy) {
			return
		}
		magnet += "&tr=" + url.QueryEscape(proxy)
	}
	trackerNames := asString(item["trackerName"]) + "," + asString(item["tracker"])
	if trackerNameHas(trackerNames, "uztracker") && strings.TrimSpace(s.GetConfig().UzTracker.Host) != "" {
		addProxy(uzTrackerAnnouncePath)
	}
	if trackerNameHas(trackerNames, "nnmclub") && s.nnmclubPasskey() != "" {
		addProxy(nnmclubAnnouncePath)
	}
	return magnet
}

// lampaItems returns a copy of items with Lampa-facing magnets enriched with
// the local tracker proxy.
func (s *Server) lampaItems(r *http.Request, items []storage.TorrentDetails) []storage.TorrentDetails {
	out := make([]storage.TorrentDetails, 0, len(items))
	for _, item := range items {
		magnet := s.lampaMagnet(r, item)
		if magnet == asString(item["magnet"]) {
			out = append(out, item)
			continue
		}
		cp := make(storage.TorrentDetails, len(item)+1)
		for k, v := range item {
			cp[k] = v
		}
		cp["magnet"] = magnet
		out = append(out, cp)
	}
	return out
}

// deadProbeMagnet swaps cleaned private-tracker announces in the dead-filter
// probe with the raw ones carrying the passkey, so tracker health is checked
// accurately inside JacOrange while the client still gets no passkey.
func (s *Server) deadProbeMagnet(ctx context.Context, magnet string) string {
	hexHash, name, trackers := core.ParseMagnet(magnet)
	if hexHash == "" || len(trackers) == 0 {
		return magnet
	}
	changed := false

	if domain := core.DomainFromHost(s.GetConfig().UzTracker.Host); domain != "" {
		if hash, ok := core.DecodeBTIH(hexHash); ok {
			hasUz := false
			for _, tr := range trackers {
				host := core.AnnounceHost(tr)
				if host == domain || strings.HasSuffix(host, "."+domain) {
					hasUz = true
					break
				}
			}
			if hasUz {
				if raw, found := s.findRawUzTrackerAnnounce(ctx, hash); found {
					kept := make([]string, 0, len(trackers)+1)
					for _, tr := range trackers {
						host := core.AnnounceHost(tr)
						if host == domain || strings.HasSuffix(host, "."+domain) {
							continue
						}
						kept = append(kept, tr)
					}
					trackers = append(kept, raw)
					changed = true
				}
			}
		}
	}

	if pass := s.nnmclubPasskey(); pass != "" {
		hasNNM := false
		for _, tr := range trackers {
			if isNNMClubHost(core.AnnounceHost(tr)) {
				hasNNM = true
				break
			}
		}
		if hasNNM {
			raw := strings.TrimRight(nnmclubAnnounceBase, "/") + "/" + url.PathEscape(pass) + "/announce"
			kept := make([]string, 0, len(trackers)+1)
			for _, tr := range trackers {
				if isNNMClubHost(core.AnnounceHost(tr)) {
					continue
				}
				kept = append(kept, tr)
			}
			trackers = append(kept, raw)
			changed = true
		}
	}

	if !changed {
		return magnet
	}
	if built := core.BuildMagnet(hexHash, name, trackers, nil); built != "" {
		return built
	}
	return magnet
}
