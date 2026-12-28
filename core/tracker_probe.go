package core

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/anacrolix/torrent/bencode"
)

// TrackerHealth is the answer of a lightweight announce probe.
//
// It is deliberately three-valued: a tracker that is blocked, rate-limited or
// answers something unexpected must not mark a torrent dead. Only an explicit
// "unregistered torrent" failure or a successful announce with zero peers is a
// negative verdict.
type TrackerHealth int

const (
	TrackerUnknown TrackerHealth = iota
	TrackerAlive
	TrackerDead
)

const (
	trackerProbeUA        = "JacOrange/2.0"
	trackerProbeTimeout   = 4 * time.Second
	trackerProbeMaxTrack  = 4
	trackerProbeBodyLimit = 64 << 10
	// Постоянный peer_id: это одноразовый опрос stopped/numwant=0, а не
	// полноценный клиент, регистрироваться на трекере нам не нужно.
	trackerProbePeerID = "-JO2000-123456789012"
)

type announceProbeResponse struct {
	FailureReason string `bencode:"failure reason"`
	Complete      *int64 `bencode:"complete"`
	Incomplete    *int64 `bencode:"incomplete"`
	Peers         any    `bencode:"peers"`
	Peers6        any    `bencode:"peers6"`
}

// ProbeTrackerHealth спрашивает HTTP(S)-трекеры из магнита, жив ли торрент.
//
// Состояние stopped + numwant=0 не добавляет нас в список пиров, но nnmclub,
// t-ru и другие трекеры отдают в ответе complete/incomplete и/или failure
// reason. UDP-трекеры не опрашиваются; если в магните есть UDP, отрицательный
// ответ HTTP-трекеров считается недоказательным (TorrentUnknown), чтобы не
// скрыть раздачу, которую ещё могут знать по UDP/DHT.
func ProbeTrackerHealth(ctx context.Context, magnet string) TrackerHealth {
	hexHash, _, trackers := ParseMagnet(magnet)
	hash, ok := DecodeBTIH(hexHash)
	if !ok || len(trackers) == 0 {
		return TrackerUnknown
	}

	client := &http.Client{Timeout: trackerProbeTimeout}
	hasUDP := false
	probed := 0
	alive, dead, unknown := 0, 0, 0

	for _, tr := range trackers {
		if ctx.Err() != nil {
			break
		}
		u, err := url.Parse(strings.TrimSpace(tr))
		if err != nil {
			continue
		}
		switch strings.ToLower(u.Scheme) {
		case "udp":
			hasUDP = true
			continue
		case "http", "https":
		default:
			continue
		}
		host := strings.ToLower(u.Hostname())
		if host == "" || host == "retracker.local" || strings.HasSuffix(host, ".local") {
			// Локальные заглушки из .torrent (retracker.local) снаружи не
			// резолвятся и ничего не говорят о раздаче.
			continue
		}
		if probed >= trackerProbeMaxTrack {
			continue
		}
		probed++

		switch probeAnnounce(ctx, client, tr, hash) {
		case announceAlive:
			alive++
		case announceDead:
			dead++
		case announceUnknown:
			unknown++
		}
		if alive > 0 {
			break
		}
	}

	switch {
	case alive > 0:
		return TrackerAlive
	case hasUDP:
		return TrackerUnknown
	case dead > 0 && unknown == 0:
		return TrackerDead
	default:
		return TrackerUnknown
	}
}

type announceProbeResult int

const (
	announceIgnored announceProbeResult = iota
	announceUnknown
	announceAlive
	announceDead
)

func probeAnnounce(ctx context.Context, client *http.Client, raw string, hash [20]byte) announceProbeResult {
	sep := "?"
	if strings.Contains(raw, "?") {
		if strings.HasSuffix(raw, "?") || strings.HasSuffix(raw, "&") {
			sep = ""
		} else {
			sep = "&"
		}
	}
	// info_hash — сырые 20 байт, percent-encoding обязателен; url.QueryEscape
	// кодирует пробел как '+', что некоторые трекеры понимают неверно.
	infoHash := strings.ReplaceAll(url.QueryEscape(string(hash[:])), "+", "%20")
	peerID := strings.ReplaceAll(url.QueryEscape(trackerProbePeerID), "+", "%20")
	target := raw + sep + "info_hash=" + infoHash +
		"&peer_id=" + peerID +
		"&port=6881&uploaded=0&downloaded=0&left=0&compact=1&numwant=0&event=stopped"

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return announceIgnored
	}
	req.Header.Set("User-Agent", trackerProbeUA)

	resp, err := client.Do(req)
	if err != nil {
		return announceIgnored
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return announceIgnored
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, trackerProbeBodyLimit))
	if err != nil || len(body) == 0 {
		return announceUnknown
	}
	if body[0] != 'd' {
		return announceUnknown
	}
	var parsed announceProbeResponse
	if err := bencode.Unmarshal(body, &parsed); err != nil {
		return announceUnknown
	}
	return classifyAnnounceResponse(parsed)
}

func classifyAnnounceResponse(r announceProbeResponse) announceProbeResult {
	reason := strings.ToLower(strings.TrimSpace(r.FailureReason))
	if reason != "" {
		if isUnregisteredReason(reason) {
			return announceDead
		}
		return announceUnknown
	}
	hasCounts := r.Complete != nil || r.Incomplete != nil
	if hasCounts {
		var complete, incomplete int64
		if r.Complete != nil {
			complete = *r.Complete
		}
		if r.Incomplete != nil {
			incomplete = *r.Incomplete
		}
		if complete+incomplete > 0 || hasAnnouncePeers(r.Peers) || hasAnnouncePeers(r.Peers6) {
			return announceAlive
		}
		return announceDead
	}
	if hasAnnouncePeers(r.Peers) || hasAnnouncePeers(r.Peers6) {
		return announceAlive
	}
	return announceUnknown
}

func isUnregisteredReason(reason string) bool {
	for _, phrase := range []string{
		"unregistered torrent",
		"torrent not registered",
		"torrent not found",
		"torrent does not exist",
		"torrent not exists",
		"unknown torrent",
		"no such torrent",
	} {
		if strings.Contains(reason, phrase) {
			return true
		}
	}
	return false
}

func hasAnnouncePeers(v any) bool {
	switch x := v.(type) {
	case string:
		return len(x) > 0
	case []any:
		return len(x) > 0
	}
	return false
}
