package storage

import "jacorange/core"

// BucketKeyOf reconstructs the bucket key a stored record belongs to. Records
// returned by FindByBTIH (and searches) carry the stored _sn/_so aliases when
// the backend has them; otherwise the aliases are derived from name and
// originalname exactly as the parsers do when saving.
func BucketKeyOf(t TorrentDetails) string {
	sn := asString(t["_sn"])
	so := asString(t["_so"])
	if sn == "" && so == "" {
		sn = core.SearchName(asString(t["name"]))
		so = core.SearchName(asString(t["originalname"]))
	}
	if sn == "" {
		sn = so
	}
	if so == "" {
		so = sn
	}
	if sn == "" {
		return ""
	}
	return sn + ":" + so
}
