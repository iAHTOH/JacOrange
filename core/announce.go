package core

import (
	"net/url"
	"sort"
	"strings"
)

// Announce URLs are not inert metadata: a private tracker mints the URL per
// account and puts the credential in it — mazepa uses `?uk=`, rutracker and
// nnmclub pass `?pk=`, others use a 32-hex path token. jacorange republishes what
// it stores (search API, torznab, the DHT federation), so every announce URL
// has to be cleaned before it leaves the parser and, more importantly, has to
// be classified: only a public tracker may be promoted into the DHT.
//
// The rule is deny-by-default: an announce URL is public only when its host is
// on the known-open list. A tracker nobody here has heard of is treated as
// private, because the cost of being wrong the other way is an operator's
// account.

// openTrackers are hosts that accept anyone's announce and never carry an
// account credential in the URL.
var openTrackers = map[string]struct{}{
	"tracker.opentrackr.org":        {},
	"open.demonii.com":              {},
	"open.stealth.si":               {},
	"tracker.torrent.eu.org":        {},
	"exodus.desync.com":             {},
	"tracker.openbittorrent.com":    {},
	"explodie.org":                  {},
	"tracker.dler.org":              {},
	"tracker.tiny-vps.com":          {},
	"bt.t-ru.org":                   {},
	"bt2.t-ru.org":                  {},
	"bt3.t-ru.org":                  {},
	"bt4.t-ru.org":                  {},
	"retracker.local":               {},
	"tracker.bt4g.com":              {},
	"tracker.files.fm":              {},
	"opentracker.i2p.rocks":         {},
	"tracker.openbittorrent.org":    {},
	"tracker.leechers-paradise.org": {},
	"coppersurfer.tk":               {},
	"tracker.ilibr.org":             {},
	"tracker.internetwarriors.net":  {},
	"tracker2.itzmx.com":            {},
	"9.rarbg.to":                    {},
	"tracker.coppersurfer.tk":       {},
}

// credentialParams are query parameters that carry an account credential.
// Everything listed here is dropped from an announce URL before it is stored.
var credentialParams = map[string]struct{}{
	"uk": {}, "pk": {}, "passkey": {}, "pass": {}, "key": {}, "token": {},
	"auth": {}, "authkey": {}, "apikey": {}, "api_key": {}, "secret": {},
	"sid": {}, "uid": {}, "user": {}, "u": {}, "p": {}, "login": {}, "hash": {},
}

// IsHexToken reports whether s looks like a per-account token: 32 or 40 hex
// characters (the shapes trackers use for personal announce keys).
func IsHexToken(s string) bool {
	s = strings.TrimSpace(s)
	if len(s) != 32 && len(s) != 40 {
		return false
	}
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
		case r >= 'a' && r <= 'f':
		case r >= 'A' && r <= 'F':
		default:
			return false
		}
	}
	return true
}

// CleanAnnounceURL strips account credentials from an announce URL and returns
// the part that is safe to publish: no userinfo, no credential query
// parameters, no hex path token. It returns "" when nothing usable is left.
func CleanAnnounceURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" && scheme != "udp" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return ""
	}
	u.Scheme = scheme
	u.User = nil
	u.Fragment = ""

	// Path: drop hex token segments ("/announce/0123…abcd" or "/0123…/announce").
	if u.Path != "" {
		segs := strings.Split(u.Path, "/")
		out := make([]string, 0, len(segs))
		for _, seg := range segs {
			if seg != "" && IsHexToken(seg) {
				continue
			}
			out = append(out, seg)
		}
		u.Path = strings.Join(out, "/")
		if u.Path == "" {
			u.Path = "/"
		}
	}

	if u.RawQuery != "" {
		q := u.Query()
		// The query is only re-encoded when something had to go: a tracker that
		// spells its path as ?magnet must not come back as ?magnet=, and a
		// parameter order that already works stays as it was.
		dirty := false
		for k := range q {
			if _, ok := credentialParams[strings.ToLower(k)]; ok {
				delete(q, k)
				dirty = true
				continue
			}
			// A bare 32/40-hex value under any name is a token as well.
			vals := q[k]
			kept := make([]string, 0, len(vals))
			for _, v := range vals {
				if IsHexToken(v) {
					dirty = true
					continue
				}
				kept = append(kept, v)
			}
			if len(kept) == 0 {
				delete(q, k)
				continue
			}
			q[k] = kept
		}
		if dirty {
			u.RawQuery = q.Encode()
		}
	}
	return u.String()
}

// AnnounceHost returns the lower-cased host of an announce URL.
func AnnounceHost(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// IsPublicAnnounce reports whether an announce URL may be published (into the
// DHT, into a magnet handed to a client). Deny-by-default: the host must be a
// known open tracker and the URL must be clean.
func IsPublicAnnounce(raw string) bool {
	host := AnnounceHost(raw)
	if host == "" {
		return false
	}
	if _, ok := openTrackers[host]; ok {
		return true
	}
	// Subdomains of a known open tracker inherit the classification.
	for h := host; ; {
		i := strings.IndexByte(h, '.')
		if i < 0 {
			break
		}
		h = h[i+1:]
		if _, ok := openTrackers[h]; ok {
			return true
		}
	}
	return false
}

// IsPrivateAnnounce is the inverse of IsPublicAnnounce: an announce URL that
// must not be published. It is spelled out separately because most call sites
// read better as a question about privacy.
func IsPrivateAnnounce(raw string) bool { return !IsPublicAnnounce(raw) }

// CleanAnnounceList cleans, dedupes and sorts a list of announce URLs.
func CleanAnnounceList(list []string) []string {
	seen := make(map[string]struct{}, len(list))
	out := make([]string, 0, len(list))
	for _, raw := range list {
		c := CleanAnnounceURL(raw)
		if c == "" {
			continue
		}
		if _, ok := seen[c]; ok {
			continue
		}
		seen[c] = struct{}{}
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

// PublicAnnounces filters a list down to the URLs that may be published.
func PublicAnnounces(list []string) []string {
	out := make([]string, 0, len(list))
	for _, raw := range CleanAnnounceList(list) {
		if IsPublicAnnounce(raw) {
			out = append(out, raw)
		}
	}
	return out
}

// AnnounceHasCredential reports whether the raw URL carries something that had
// to be cleaned away — used to notice that a tracker mints account URLs.
func AnnounceHasCredential(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	if u.User != nil {
		return true
	}
	for k := range u.Query() {
		if _, ok := credentialParams[strings.ToLower(k)]; ok {
			return true
		}
	}
	for _, seg := range strings.Split(u.Path, "/") {
		if seg != "" && IsHexToken(seg) {
			return true
		}
	}
	return false
}
