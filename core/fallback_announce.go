package core

import "strings"

// publicFallbackAnnounces — небольшая стабильная выборка открытых трекеров.
// Нужна для раздач NNMClub/Kinozal: их собственные announce требуют passkey
// (или отдают «unregistered torrent pass» для гостевого ключа), а очищенный
// magnet для клиента остаётся без рабочего трекера. TorrServer тогда не может
// получить metadata. Эти трекеры принимают любой info_hash и реально отвечают
// пирами для популярных раздач.
var publicFallbackAnnounces = []string{
	"http://tracker.internetwarriors.net:1337/announce",
	"http://tracker2.itzmx.com:6961/announce",
	"udp://tracker.opentrackr.org:1337/announce",
	"udp://open.stealth.si:80/announce",
}

// PublicFallbackAnnounces returns a copy of the open-tracker fallback list.
func PublicFallbackAnnounces() []string {
	out := make([]string, len(publicFallbackAnnounces))
	copy(out, publicFallbackAnnounces)
	return out
}

// fallbackAnnounces — публичные announce-URL известных трекеров, для которых
// запись может хранить «голый» magnet (только xt=urn:btih:...).
//
// Так, портал NNM-Club отдаёт в списке inline-магнит без tr=, а полноценные
// трекеры появляются только после скачивания .torrent. Если скачивание не
// удалось, TorrServer получает магнит без единого трекера, а фильтр мёртвых
// раздач не может спросить трекер. Подставляем стабильный список трекеров
// самого трекера.
var fallbackAnnounces = map[string][]string{
	"nnmclub": {
		"http://bt.searchtor.to/announce",
		"http://bt02.ipv6.nnm-club.cc:2710/announce",
		"http://bt02.nnm-club.cc:2710/announce",
		"http://ipv6.bt.searchtor.to/announce",
	},
}

// FallbackAnnouncesForTrackers returns the known announce URLs for the tracker
// names carried by a record (the merged field can be "uztracker, nnmclub").
func FallbackAnnouncesForTrackers(trackerNames string) []string {
	var out []string
	seen := map[string]struct{}{}
	add := func(tr string) {
		if _, ok := seen[tr]; ok {
			return
		}
		seen[tr] = struct{}{}
		out = append(out, tr)
	}
	matched := false
	for _, raw := range strings.Split(trackerNames, ",") {
		name := strings.ToLower(strings.TrimSpace(raw))
		if name == "" {
			continue
		}
		for _, tr := range fallbackAnnounces[name] {
			matched = true
			add(tr)
		}
	}
	if matched {
		for _, tr := range publicFallbackAnnounces {
			add(tr)
		}
	}
	return out
}

// WithFallbackAnnounces дописывает трекеры трекера в магнит, у которого их
// нет. Магнит с собственными tr= не трогается.
func WithFallbackAnnounces(magnet, trackerNames string) string {
	hexHash, name, trackers := ParseMagnet(magnet)
	if hexHash == "" || len(trackers) > 0 {
		return magnet
	}
	defaults := FallbackAnnouncesForTrackers(trackerNames)
	if len(defaults) == 0 {
		return magnet
	}
	if built := BuildMagnet(hexHash, name, defaults, nil); built != "" {
		return built
	}
	return magnet
}
