package core

import (
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"net/url"
	"sort"
	"strings"

	"github.com/anacrolix/torrent/bencode"
)

// torrentMeta mirrors the two fields of a .torrent that matter for a magnet.
// Info is captured as raw bencode bytes so its SHA-1 is computed over the
// exact encoded dictionary, byte for byte.
type torrentMeta struct {
	Announce     string        `bencode:"announce"`
	AnnounceList [][]string    `bencode:"announce-list,omitempty,ignore_unmarshal_type_error"`
	Info         bencode.Bytes `bencode:"info"`
}

func TorrentBytesToMagnet(data []byte) string {
	magnet, err := TorrentBytesToMagnetErr(data)
	if err != nil {
		return ""
	}
	return magnet
}

// TorrentBytesToMagnetErr is like TorrentBytesToMagnet but also returns the error.
func TorrentBytesToMagnetErr(data []byte) (string, error) {
	infoRaw, name, announces, err := parseTorrentMeta(data)
	if err != nil {
		return "", err
	}
	if len(infoRaw) == 0 {
		return "", errors.New("no info dict found")
	}
	h := sha1.Sum(infoRaw)
	return buildTorrentMagnet(hex.EncodeToString(h[:]), name, announces), nil
}

// TorrentBytesToMagnetNoTrackersErr derives the magnet from the info dict but
// drops the announce list, yielding a bare `xt`+`dn` link.
//
// Use this whenever the .torrent could only be obtained while logged in: many
// trackers mint the announce URL per account (mazepa embeds `uk=<passkey>`,
// identical across every torrent the account downloads). Those URLs must never
// reach a magnet, because magnets are republished through the search API,
// torznab and /sync — one parse would hand the operator's passkey to every
// consumer of this instance. Peers still resolve via DHT/PEX.
func TorrentBytesToMagnetNoTrackersErr(data []byte) (string, error) {
	infoRaw, name, _, err := parseTorrentMeta(data)
	if err != nil {
		return "", err
	}
	if len(infoRaw) == 0 {
		return "", errors.New("no info dict found")
	}
	h := sha1.Sum(infoRaw)
	return buildTorrentMagnet(hex.EncodeToString(h[:]), name, nil), nil
}

func buildTorrentMagnet(hexHash, name string, announces []string) string {
	if strings.TrimSpace(hexHash) == "" {
		return ""
	}
	parts := []string{"magnet:?xt=urn:btih:" + strings.ToLower(strings.TrimSpace(hexHash))}
	if strings.TrimSpace(name) != "" {
		parts = append(parts, "dn="+url.QueryEscape(name))
	}
	seen := map[string]struct{}{}
	uniq := make([]string, 0, len(announces))
	for _, tr := range announces {
		tr = strings.TrimSpace(tr)
		if tr == "" {
			continue
		}
		if _, ok := seen[tr]; ok {
			continue
		}
		seen[tr] = struct{}{}
		uniq = append(uniq, tr)
	}
	sort.Strings(uniq)
	for _, tr := range uniq {
		parts = append(parts, "tr="+url.QueryEscape(tr))
	}
	return strings.Join(parts, "&")
}

func parseTorrentMeta(data []byte) ([]byte, string, []string, error) {
	if len(data) == 0 || data[0] != 'd' {
		return nil, "", nil, errors.New("torrent root is not dict")
	}
	var meta torrentMeta
	if err := bencode.Unmarshal(data, &meta); err != nil {
		var trailing bencode.ErrUnusedTrailingBytes
		if !errors.As(err, &trailing) {
			return nil, "", nil, err
		}
	}
	if len(meta.Info) == 0 {
		return nil, "", []string{}, nil
	}
	announces := make([]string, 0, 1+len(meta.AnnounceList))
	if meta.Announce != "" {
		announces = append(announces, meta.Announce)
	}
	for _, tier := range meta.AnnounceList {
		announces = append(announces, tier...)
	}
	return []byte(meta.Info), torrentNameFromInfo(meta.Info), announces, nil
}

func torrentNameFromInfo(infoRaw []byte) string {
	if len(infoRaw) == 0 {
		return ""
	}
	var info struct {
		Name string `bencode:"name"`
	}
	if err := bencode.Unmarshal(infoRaw, &info); err != nil {
		return ""
	}
	return info.Name
}
