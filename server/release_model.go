package server

import (
	"crypto/md5"
	"encoding/hex"
	"sort"
	"strings"
	"time"

	"jacorange/storage"
)

// releaseModel is the protocol-neutral middle step shared by Torznab XML and
// the Prowlarr JSON feed. Both renderers used to re-derive title, magnet,
// guid, size and categories independently; a disagreement between them was
// invisible until a client saw two different identities for the same row.
type releaseModel struct {
	Torrent      storage.TorrentDetails // enriched clone used for extra fields
	Title        string
	Display      string
	Magnet       string
	Details      string
	Tracker      string
	Seeders      int
	Leechers     int
	Peers        int
	Size         int64
	InfoHash     string
	GUID         string
	Published    time.Time
	Categories   []int
	CategoryDesc string
}

func (s *Server) buildReleaseModel(src storage.TorrentDetails, rqnum, enrich bool) releaseModel {
	t := s.enrichTorrentWithTracks(cloneMap(src))
	title := asString(t["title"])
	if title == "" {
		title = "Unknown"
	}
	display := title
	if enrich {
		if voices := stringsFrom(t["voices"]); len(voices) > 0 {
			display = title + " | [" + strings.Join(voices, " ") + "].rus"
		}
	}
	magnet := asString(t["magnet"])
	details := asString(normalizeDetailURL(t["url"]))
	tracker := asString(t["trackerName"])
	seeders := asInt(t["sid"])
	leechers := asInt(t["pir"])
	peers := seeders
	if leechers > 0 {
		peers = seeders + leechers
	}
	infohash := infoHashFromMagnet(magnet)
	guid := infohash
	if guid == "" {
		sum := md5.Sum([]byte(display))
		guid = hex.EncodeToString(sum[:])
	}
	published := recordTime(t, "createTime")
	if published.IsZero() || published.Year() < 2000 {
		published = time.Now()
	}
	published = published.UTC()
	cats, desc := categories(t)
	sort.Ints(cats)
	return releaseModel{
		Torrent:      t,
		Title:        title,
		Display:      display,
		Magnet:       magnet,
		Details:      details,
		Tracker:      tracker,
		Seeders:      seeders,
		Leechers:     leechers,
		Peers:        peers,
		Size:         int64(parseSize(t)),
		InfoHash:     infohash,
		GUID:         guid,
		Published:    published,
		Categories:   cats,
		CategoryDesc: desc,
	}
}
