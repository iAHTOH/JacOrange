package server

import (
	"strings"

	"jacorange/core"
)

// parseBTIHQuery recognises the ways a client spells an info-hash: bare 40-hex
// or 32-base32, "urn:btih:<hash>", or a full magnet link. It is the single
// parser shared by the search endpoints and fixes the old regex-only path that
// ignored base32 hashes.
func parseBTIHQuery(raw string) ([20]byte, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return [20]byte{}, false
	}
	lower := strings.ToLower(raw)
	if strings.HasPrefix(lower, "magnet:") {
		return core.MagnetBTIH(raw)
	}
	if strings.HasPrefix(lower, "urn:btih:") {
		return core.DecodeBTIH(raw[len("urn:btih:"):])
	}
	return core.DecodeBTIH(raw)
}
