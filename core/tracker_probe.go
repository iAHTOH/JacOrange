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
		if nnmclubTrackerHost(host) && !nnmclubHasUsablePasskey(u) {
			// NNMClub/xbt требует account passkey. Гостевой .torrent несёт
			// dummy-ключ ffffffff…, а inline-магнит портала — вообще без
			// ключа; на такой announce трекер отвечает «unregistered torrent
			// pass» даже для живой раздачи. Такой опрос ничего не доказывает
			// и не должен приводить к скрытию строки.
			unknown++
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
	// xbt-трекеры (NNMClub и др.) отвечают «unregistered torrent pass», когда
	// не подошёл passkey (гостевой/фиктивный/отозванный). Это ошибка
	// авторизации, а не доказательство, что раздачи нет: живая раздача с
	// гостевым .torrent получает именно этот ответ. Настоящее удаление —
	// «unregistered torrent» / «torrent not registered».
	if strings.Contains(reason, "unregistered torrent pass") {
		return false
	}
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

// nnmclubTrackerHost reports whether host is one of NNMClub's announce
// endpoints (bt.searchtor.to, bt02.nnm-club.cc, ...). Their HTTP announce
// needs the account passkey to answer; without it xbt refuses every hash with
// "unregistered torrent pass".
func nnmclubTrackerHost(host string) bool {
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

// nnmclubHasUsablePasskey checks both announce URL forms NNMClub has used:
// /<passkey>/announce and announce?uk=<passkey>. Guest .torrent downloads
// carry a dummy key starting with ffffffff (or all f/0), which the tracker
// rejects; treating it as a credential would only produce a false dead
// verdict.
func nnmclubHasUsablePasskey(u *url.URL) bool {
	if u == nil {
		return false
	}
	q := u.Query()
	for _, name := range []string{"uk", "pk", "passkey"} {
		if nnmclubPasskeyUsable(q.Get(name)) {
			return true
		}
	}
	for _, seg := range strings.Split(u.Path, "/") {
		if len(seg) == 32 && nnmclubPasskeyUsable(seg) {
			return true
		}
	}
	return false
}

func nnmclubPasskeyUsable(key string) bool {
	key = strings.ToLower(strings.TrimSpace(key))
	if key == "" {
		return false
	}
	if strings.HasPrefix(key, "ffffffff") {
		return false
	}
	allZero, allF := true, true
	for _, r := range key {
		if r != '0' {
			allZero = false
		}
		if r != 'f' {
			allF = false
		}
	}
	return !allZero && !allF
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
