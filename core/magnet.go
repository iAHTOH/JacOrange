package core

import (
	"encoding/base32"
	"encoding/hex"
	"net/url"
	"sort"
	"strings"
)

// DecodeBTIH reads an info-hash written either as 40 hex characters or as the
// 32-character base32 form some magnets still use.
func DecodeBTIH(s string) ([20]byte, bool) {
	var out [20]byte
	s = strings.TrimSpace(s)
	if s == "" {
		return out, false
	}
	if len(s) == 40 {
		if b, err := hex.DecodeString(s); err == nil && len(b) == 20 {
			copy(out[:], b)
			return out, true
		}
		return out, false
	}
	if len(s) == 32 {
		if b, err := base32.StdEncoding.DecodeString(strings.ToUpper(s)); err == nil && len(b) == 20 {
			copy(out[:], b)
			return out, true
		}
	}
	return out, false
}

// EncodeBTIH renders an info-hash the way magnets, trackers and the search
// API spell it: lower-case hex.
func EncodeBTIH(h [20]byte) string {
	return hex.EncodeToString(h[:])
}

// ParseMagnet pulls the parts jacorange cares about out of a magnet link: the
// info-hash (hex), the display name and every announce URL. The info-hash is
// empty when the link carries none jacorange can decode.
func ParseMagnet(raw string) (hexHash, name string, trackers []string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", nil
	}
	// url.Parse insists on a scheme and rejects some magnets in the wild, so
	// the query part is cut out by hand first.
	q := raw
	if i := strings.IndexByte(q, '?'); i >= 0 {
		q = q[i+1:]
	} else {
		return "", "", nil
	}
	values, err := url.ParseQuery(q)
	if err != nil {
		return "", "", nil
	}
	for _, xt := range values["xt"] {
		if strings.HasPrefix(strings.ToLower(xt), "urn:btih:") {
			hash := strings.TrimSpace(xt[len("urn:btih:"):])
			// Normalise base32 magnets to hex so callers have one spelling.
			if h, ok := DecodeBTIH(hash); ok {
				hexHash = EncodeBTIH(h)
			}
			break
		}
	}
	name = values.Get("dn")
	seen := map[string]struct{}{}
	for _, tr := range values["tr"] {
		tr = strings.TrimSpace(tr)
		if tr == "" {
			continue
		}
		if _, ok := seen[tr]; ok {
			continue
		}
		seen[tr] = struct{}{}
		trackers = append(trackers, tr)
	}
	return hexHash, name, trackers
}

// MagnetBTIH returns the raw info-hash of a magnet link.
func MagnetBTIH(raw string) ([20]byte, bool) {
	hexHash, _, _ := ParseMagnet(raw)
	if hexHash == "" {
		return [20]byte{}, false
	}
	return DecodeBTIH(hexHash)
}

// BuildMagnet renders a magnet link from its parts. Trackers and peers are
// deduped and sorted so two calls with the same data produce the same string —
// the search API and the sync cursor compare magnets as strings.
func BuildMagnet(hexHash, name string, trackers, peers []string) string {
	hexHash = strings.ToLower(strings.TrimSpace(hexHash))
	if hexHash == "" {
		return ""
	}
	parts := []string{"magnet:?xt=urn:btih:" + hexHash}
	if name = strings.TrimSpace(name); name != "" {
		parts = append(parts, "dn="+magnetEscape(name))
	}
	for _, tr := range sortedUnique(trackers) {
		parts = append(parts, "tr="+magnetEscape(tr))
	}
	for _, p := range sortedUnique(peers) {
		parts = append(parts, "x.pe="+magnetEscape(p))
	}
	return strings.Join(parts, "&")
}

// magnetEscape percent-encodes a magnet value. url.QueryEscape turns a space
// into '+', which magnet parsers do not decode back; %20 is understood by
// every client.
func magnetEscape(s string) string {
	return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
}

func sortedUnique(list []string) []string {
	seen := make(map[string]struct{}, len(list))
	out := make([]string, 0, len(list))
	for _, raw := range list {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if _, ok := seen[raw]; ok {
			continue
		}
		seen[raw] = struct{}{}
		out = append(out, raw)
	}
	sort.Strings(out)
	return out
}
