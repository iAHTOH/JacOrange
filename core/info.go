package core

import (
	"crypto/sha1"
	"errors"
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"
)

// TorrentInfo is the part of a BitTorrent info dictionary jacorange works with:
// what the metadata spider needs to turn raw ut_metadata bytes into a record
// the search API can serve.
//
// Only the v1 info dictionary is interpreted. A hybrid torrent carries both
// dictionaries and its v1 hash is what every tracker, DHT node and search
// client keys on; a v2-only torrent has no v1 info-hash, so the hash here is
// simply sha1 over the dictionary as it was served.
type TorrentInfo struct {
	InfoHash    [20]byte
	Name        string
	Length      int64
	PieceLength int64
	Private     bool
	Files       []TorrentFile
}

// TorrentFile is one file inside a multi-file torrent.
type TorrentFile struct {
	Path   string `json:"path"`
	Length int64  `json:"length"`
}

// TotalLength is the size of the whole torrent: the single file's length or
// the sum of the file list.
func (i TorrentInfo) TotalLength() int64 {
	if len(i.Files) == 0 {
		return i.Length
	}
	var n int64
	for _, f := range i.Files {
		n += f.Length
	}
	return n
}

// IsSingleFile reports whether the info dictionary describes one file (a
// movie) rather than a directory (a season pack).
func (i TorrentInfo) IsSingleFile() bool { return len(i.Files) == 0 }

// InfoFromBytes parses a bencoded info dictionary (as served by ut_metadata)
// and derives the v1 info-hash from the exact bytes it was given — the hash is
// sha1 over the dictionary, so the input must not be re-encoded first.
func InfoFromBytes(raw []byte) (TorrentInfo, error) {
	info := TorrentInfo{}
	if len(raw) == 0 {
		return info, errors.New("empty info dictionary")
	}
	if raw[0] != 'd' {
		return info, fmt.Errorf("info dictionary does not start with 'd' (got %q)", raw[0])
	}
	info.InfoHash = sha1.Sum(raw)
	dec := &bdecoder{b: raw}
	v, err := dec.value()
	if err != nil {
		return info, err
	}
	dict, ok := v.(map[string]any)
	if !ok {
		return info, errors.New("info dictionary is not a dictionary")
	}
	if s, ok := dict["name"].(string); ok {
		info.Name = strings.TrimSpace(s)
	}
	if n, ok := dict["length"].(int64); ok {
		info.Length = n
	}
	if n, ok := dict["piece length"].(int64); ok {
		info.PieceLength = n
	}
	if n, ok := dict["private"].(int64); ok {
		info.Private = n != 0
	}
	if files, ok := dict["files"].([]any); ok {
		for _, fv := range files {
			fd, ok := fv.(map[string]any)
			if !ok {
				continue
			}
			length, _ := fd["length"].(int64)
			var segs []string
			switch p := fd["path"].(type) {
			case []any:
				for _, seg := range p {
					if s, ok := seg.(string); ok && s != "" {
						segs = append(segs, s)
					}
				}
			case string:
				segs = append(segs, p)
			}
			if len(segs) == 0 {
				continue
			}
			info.Files = append(info.Files, TorrentFile{
				Path:   path.Join(segs...),
				Length: length,
			})
		}
		sort.Slice(info.Files, func(a, b int) bool {
			if info.Files[a].Length != info.Files[b].Length {
				return info.Files[a].Length > info.Files[b].Length
			}
			return info.Files[a].Path < info.Files[b].Path
		})
	}
	if info.Name == "" && len(info.Files) > 0 {
		info.Name = strings.TrimSuffix(path.Base(info.Files[0].Path), path.Ext(info.Files[0].Path))
	}
	if info.Name == "" {
		return info, errors.New("info dictionary has no name")
	}
	return info, nil
}

// bdecoder is a minimal bencode reader for info dictionaries. It walks every
// value rather than skipping unknown keys, so a truncated dictionary fails
// instead of yielding a half-read name.
type bdecoder struct {
	b []byte
	i int
}

func (d *bdecoder) value() (any, error) {
	if d.i >= len(d.b) {
		return nil, errors.New("bencode: unexpected end of input")
	}
	switch c := d.b[d.i]; {
	case c == 'i':
		return d.integer()
	case c == 'l':
		return d.list()
	case c == 'd':
		return d.dict()
	case c >= '0' && c <= '9':
		return d.str()
	default:
		return nil, fmt.Errorf("bencode: unexpected byte %q at %d", c, d.i)
	}
}

func (d *bdecoder) integer() (int64, error) {
	d.i++ // 'i'
	end := -1
	for j := d.i; j < len(d.b); j++ {
		if d.b[j] == 'e' {
			end = j
			break
		}
	}
	if end < 0 {
		return 0, errors.New("bencode: unterminated integer")
	}
	n, err := strconv.ParseInt(string(d.b[d.i:end]), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("bencode: bad integer %q", string(d.b[d.i:end]))
	}
	d.i = end + 1
	return n, nil
}

func (d *bdecoder) str() (string, error) {
	colon := -1
	for j := d.i; j < len(d.b); j++ {
		if d.b[j] == ':' {
			colon = j
			break
		}
	}
	if colon < 0 {
		return "", errors.New("bencode: unterminated string length")
	}
	n, err := strconv.Atoi(string(d.b[d.i:colon]))
	if err != nil || n < 0 {
		return "", fmt.Errorf("bencode: bad string length %q", string(d.b[d.i:colon]))
	}
	start := colon + 1
	if start+n > len(d.b) {
		return "", errors.New("bencode: string runs past the end of input")
	}
	d.i = start + n
	return string(d.b[start : start+n]), nil
}

func (d *bdecoder) list() ([]any, error) {
	d.i++ // 'l'
	out := []any{}
	for {
		if d.i >= len(d.b) {
			return nil, errors.New("bencode: unterminated list")
		}
		if d.b[d.i] == 'e' {
			d.i++
			return out, nil
		}
		v, err := d.value()
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
}

func (d *bdecoder) dict() (map[string]any, error) {
	d.i++ // 'd'
	out := map[string]any{}
	for {
		if d.i >= len(d.b) {
			return nil, errors.New("bencode: unterminated dictionary")
		}
		if d.b[d.i] == 'e' {
			d.i++
			return out, nil
		}
		key, err := d.str()
		if err != nil {
			return nil, err
		}
		v, err := d.value()
		if err != nil {
			return nil, err
		}
		out[key] = v
	}
}
