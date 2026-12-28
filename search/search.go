package search

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"jacorange/app"
	"jacorange/core"
	"jacorange/storage"
)

func keyList(keys map[string]struct{}) []string {
	out := make([]string, 0, len(keys))
	for k := range keys {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

type QualityRow struct {
	Qualitys   map[int]struct{}
	Types      map[string]struct{}
	Languages  map[string]struct{}
	CreateTime time.Time
	UpdateTime time.Time
}

// WithTimeout derives the bounded context every local-index search runs under.
// The budget is configurable (search_timeout_ms) and defaults to 10 seconds.
func WithTimeout(ctx context.Context, cfg app.Config) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(ctx, cfg.SearchTimeout())
}

// masterEntriesContext asks a context-aware source (PostgreSQL) to bound the
// master index rebuild by ctx; in-memory sources fall back to MasterEntries.
func masterEntriesContext(ctx context.Context, src storage.BucketSource) map[string]storage.TorrentInfo {
	if s, ok := src.(interface {
		MasterEntriesContext(context.Context) map[string]storage.TorrentInfo
	}); ok {
		return s.MasterEntriesContext(ctx)
	}
	return src.MasterEntries()
}

// matchingKeysContext is MatchingKeys with the search context propagated to
// the PostgreSQL query. The interface method stays on BucketSource for the
// in-memory backend; context-aware backends implement the optional variant.
func matchingKeysContext(ctx context.Context, src storage.BucketSource, terms []string, partial bool, limit int) map[string]struct{} {
	if s, ok := src.(interface {
		MatchingKeysContext(context.Context, []string, bool, int) map[string]struct{}
	}); ok {
		return s.MatchingKeysContext(ctx, terms, partial, limit)
	}
	return src.MatchingKeys(terms, partial, limit)
}

func JackettSearchWithContext(ctx context.Context, src storage.BucketSource, p storage.SearchParams) (storage.JackettResult, error) {
	ctx, cancel := WithTimeout(ctx, src.GetConfig())
	defer cancel()
	if err := ctx.Err(); err != nil {
		return storage.JackettResult{Results: []storage.TorrentDetails{}}, err
	}
	torrents := make(map[string]storage.TorrentDetails, 64)
	rqnum := p.IsSerial == -1 && p.UserAgent == "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/106.0.0.0 Safari/537.36"

	query, title, titleOriginal, year, isSerial := p.Query, p.Title, p.TitleOriginal, p.Year, p.IsSerial
	if rqnum && query != "" {
		if qtitle, qorig, qyear, ok, reject := parseRqNum(query); reject {
			return storage.JackettResult{Results: []storage.TorrentDetails{}, RqNum: rqnum}, nil
		} else if ok {
			title, titleOriginal, year = qtitle, qorig, qyear
		}
	}
	isSerial = mapCategory(isSerial, p.CategoryRaw)

	// `t` arrives owned: OpenRead returns a deep-copy bucket per call, so each
	// torrent map is unique to this search. Storing it directly avoids cloning
	// every result — saves ~50 allocations per torrent × thousands of search
	// hits.
	add := func(t storage.TorrentDetails) {
		if !trackerAllowed(src.GetConfig(), asString(t["trackerName"])) {
			return
		}
		urlv := asString(t["url"])
		if urlv == "" {
			return
		}
		if prev, ok := torrents[urlv]; ok {
			if torrentTime(t, "updateTime").After(torrentTime(prev, "updateTime")) {
				torrents[urlv] = t
			}
			return
		}
		torrents[urlv] = t
	}

	if strings.TrimSpace(title) != "" || strings.TrimSpace(titleOriginal) != "" {
		n := core.SearchName(title)
		o := core.SearchName(titleOriginal)
		keys := limitKeysMap(src.GetConfig(), matchingKeysContext(ctx, src, []string{n, o}, false, 0))
		buckets, err := src.OpenReadMany(ctx, keys)
		if err != nil {
			return storage.JackettResult{Results: []storage.TorrentDetails{}, RqNum: rqnum}, err
		}
		for _, key := range keys {
			bucket := buckets[key]
			for _, t := range bucket {
				if len(asStringSlice(t["types"])) == 0 || strings.Contains(asString(t["title"]), " КПК") {
					continue
				}
				name := asString(t["_sn"])
				if name == "" {
					name = core.SearchName(asString(t["name"]))
				}
				original := asString(t["_so"])
				if original == "" {
					original = core.SearchName(asString(t["originalname"]))
				}
				if (n != "" && n == name) || (o != "" && o == original) {
					if matchJackettExact(t, isSerial, year) {
						add(t)
					}
				}
			}
		}
	} else if strings.TrimSpace(query) != "" && len(strings.TrimSpace(query)) > 1 {
		s := core.SearchName(query)
		if s != "" {
			var torrentsSearchErr error
			torrentsSearch := func(exact, exactdb bool) {
				limit := 0
				if !exactdb && limitReads(src.GetConfig()) {
					limit = src.GetConfig().MaxReadFile
				}
				keys := limitKeysMap(src.GetConfig(), matchingKeysContext(ctx, src, []string{s}, !exactdb, limit))
				buckets, err := src.OpenReadMany(ctx, keys)
				if err != nil {
					torrentsSearchErr = err
					return
				}
				for _, key := range keys {
					bucket := buckets[key]
					for _, t := range bucket {
						if exact {
							sn := asString(t["_sn"])
							if sn == "" {
								sn = core.SearchName(asString(t["name"]))
							}
							so := asString(t["_so"])
							if so == "" {
								so = core.SearchName(asString(t["originalname"]))
							}
							if sn != s && so != s {
								continue
							}
						}
						if len(asStringSlice(t["types"])) == 0 || strings.Contains(asString(t["title"]), " КПК") {
							continue
						}
						if matchJackettSearch(t, isSerial, year) {
							add(t)
						}
					}
				}
			}

			// Free text is a partial title search even when an exact alias exists.
			// Card requests above remain exact and year/type constrained.
			torrentsSearch(false, false)
			if torrentsSearchErr != nil {
				return storage.JackettResult{Results: []storage.TorrentDetails{}, RqNum: rqnum}, torrentsSearchErr
			}
		}
	}

	items := orderTorrentValues(torrents)
	if (!rqnum && src.GetConfig().MergeDuplicates) || (rqnum && src.GetConfig().MergeNumDuplicates) {
		items = mergeDuplicateMagnets(items)
	}
	if p.APIKey == "rus" {
		filtered := make([]storage.TorrentDetails, 0, len(items))
		for _, item := range items {
			langs := makeStringSet(asStringSlice(item["languages"]))
			types := makeStringSet(asStringSlice(item["types"]))
			if _, ok := langs["rus"]; ok {
				filtered = append(filtered, item)
				continue
			}
			if _, ok := types["sport"]; ok {
				filtered = append(filtered, item)
				continue
			}
			if _, ok := types["tvshow"]; ok {
				filtered = append(filtered, item)
				continue
			}
			if _, ok := types["docuserial"]; ok {
				filtered = append(filtered, item)
			}
		}
		items = filtered
	}
	return storage.JackettResult{Results: items, RqNum: rqnum}, nil
}

func TorrentsSearchWithContext(ctx context.Context, src storage.BucketSource, p storage.TorrentsParams) ([]storage.TorrentDetails, error) {
	ctx, cancel := WithTimeout(ctx, src.GetConfig())
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	search := strings.TrimSpace(p.Search)
	if search == "" || len(search) == 1 {
		return []storage.TorrentDetails{}, nil
	}
	mdb := masterEntriesContext(ctx, src)
	torrents := make(map[string]storage.TorrentDetails, 64)
	// See add() in JackettSearch for why cloneTorrent is unnecessary here.
	add := func(t storage.TorrentDetails) {
		if !trackerAllowed(src.GetConfig(), asString(t["trackerName"])) {
			return
		}
		urlv := asString(t["url"])
		if urlv == "" {
			return
		}
		if prev, ok := torrents[urlv]; ok {
			if torrentTime(t, "updateTime").After(torrentTime(prev, "updateTime")) {
				torrents[urlv] = t
			}
			return
		}
		torrents[urlv] = t
	}
	_s := core.SearchName(search)
	_alt := core.SearchName(p.AltName)
	keys := make([]string, 0, 64)
	if p.Exact {
		for key := range mdb {
			if strings.HasPrefix(key, _s+":") || strings.HasSuffix(key, ":"+_s) || (_alt != "" && strings.Contains(key, _alt)) {
				keys = append(keys, key)
			}
		}
	} else {
		for key := range mdb {
			if strings.Contains(key, _s) || (_alt != "" && strings.Contains(key, _alt)) {
				keys = append(keys, key)
			}
		}
		if limitReads(src.GetConfig()) && len(keys) > src.GetConfig().MaxReadFile {
			keys = keys[:src.GetConfig().MaxReadFile]
		}
	}
	buckets, err := src.OpenReadMany(ctx, keys)
	if err != nil {
		return nil, err
	}
	for _, key := range keys {
		bucket := buckets[key]
		for _, t := range bucket {
			if len(asStringSlice(t["types"])) == 0 {
				continue
			}
			if p.Type != "" && !containsString(asStringSlice(t["types"]), p.Type) {
				continue
			}
			if p.Exact {
				n := asString(t["_sn"])
				if n == "" {
					n = core.SearchName(asString(t["name"]))
				}
				o := asString(t["_so"])
				if o == "" {
					o = core.SearchName(asString(t["originalname"]))
				}
				if n != _s && o != _s && !(_alt != "" && (n == _alt || o == _alt)) {
					continue
				}
			}
			add(t)
		}
	}
	items := orderTorrentValues(torrents)
	items = filterTorrentResults(items, p)
	if len(items) > 2000 {
		items = items[:2000]
	}
	return items, nil
}

func QualitysWith(src storage.BucketSource, name, originalname, typ string, page, take int) (map[string]map[int]storage.QualityRowJSON, error) {
	return QualitysWithContext(context.Background(), src, name, originalname, typ, page, take)
}

// BucketFilter lets a caller remove unusable records (for example dead
// torrents) before the quality table is aggregated.
type BucketFilter func(map[string]map[string]storage.TorrentDetails) map[string]map[string]storage.TorrentDetails

func QualitysWithContext(ctx context.Context, src storage.BucketSource, name, originalname, typ string, page, take int) (map[string]map[int]storage.QualityRowJSON, error) {
	return QualitysWithContextFilter(ctx, src, name, originalname, typ, page, take, nil)
}

// QualitysWithContextFilter is QualitysWithContext with an optional bucket
// filter applied after reading the buckets and before aggregation.
func QualitysWithContextFilter(ctx context.Context, src storage.BucketSource, name, originalname, typ string, page, take int, filter BucketFilter) (map[string]map[int]storage.QualityRowJSON, error) {
	ctx, cancel := WithTimeout(ctx, src.GetConfig())
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	_s := core.SearchName(name)
	_so := core.SearchName(originalname)
	if _s == "" && _so == "" {
		return map[string]map[int]storage.QualityRowJSON{}, nil
	}
	mdb := masterEntriesContext(ctx, src)
	keys := make([]string, 0, len(mdb))
	for key := range mdb {
		if _s != "" && _so != "" {
			if strings.Contains(key, _s) || strings.Contains(key, _so) {
				keys = append(keys, key)
			}
		} else if _s != "" {
			if strings.Contains(key, _s) {
				keys = append(keys, key)
			}
		} else if _so != "" && strings.Contains(key, _so) {
			keys = append(keys, key)
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		return mdb[keys[i]].UpdateTime.After(mdb[keys[j]].UpdateTime)
	})
	if limitReads(src.GetConfig()) && len(keys) > src.GetConfig().MaxReadFile {
		keys = keys[:src.GetConfig().MaxReadFile]
	}
	buckets, err := src.OpenReadMany(ctx, keys)
	if err != nil {
		return nil, err
	}
	if filter != nil {
		buckets = filter(buckets)
	}
	result := map[string]map[int]*QualityRow{}
	for _, key := range keys {
		bucket := buckets[key]
		for _, t := range bucket {
			if !trackerAllowed(src.GetConfig(), asString(t["trackerName"])) || !qualityEligible(t, typ) {
				continue
			}
			k := fmt.Sprintf("%s:%s", core.SearchName(asString(t["name"])), core.SearchName(asString(t["originalname"])))
			if _, ok := result[k]; !ok {
				result[k] = map[int]*QualityRow{}
			}
			rel := asInt(t["relased"])
			langs := makeStringSet(asStringSlice(t["languages"]))
			row, ok := result[k][rel]
			if !ok {
				row = &QualityRow{Qualitys: map[int]struct{}{}, Types: map[string]struct{}{}, Languages: map[string]struct{}{}, CreateTime: torrentTime(t, "createTime"), UpdateTime: torrentTime(t, "updateTime")}
				result[k][rel] = row
			}
			for _, tp := range asStringSlice(t["types"]) {
				row.Types[tp] = struct{}{}
			}
			for lg := range langs {
				row.Languages[lg] = struct{}{}
			}
			q := asInt(t["quality"])
			if q != 0 {
				row.Qualitys[q] = struct{}{}
			}
			ct := torrentTime(t, "createTime")
			ut := torrentTime(t, "updateTime")
			if row.CreateTime.IsZero() || (!ct.IsZero() && row.CreateTime.After(ct)) {
				row.CreateTime = ct
			}
			if ut.After(row.UpdateTime) {
				row.UpdateTime = ut
			}
		}
	}
	ordered := make([]struct {
		key string
		val map[int]*QualityRow
	}, 0, len(result))
	for k, v := range result {
		ordered = append(ordered, struct {
			key string
			val map[int]*QualityRow
		}{k, v})
	}
	sort.Slice(ordered, func(i, j int) bool {
		return maxUpdateTime(ordered[i].val).After(maxUpdateTime(ordered[j].val))
	})
	if take != -1 {
		if page <= 0 {
			page = 1
		}
		if take <= 0 {
			take = 1000
		}
		skip := (page - 1) * take
		if skip > len(ordered) {
			skip = len(ordered)
		}
		end := skip + take
		if end > len(ordered) {
			end = len(ordered)
		}
		ordered = ordered[skip:end]
	}
	out := map[string]map[int]storage.QualityRowJSON{}
	for _, item := range ordered {
		inner := map[int]storage.QualityRowJSON{}
		for year, row := range item.val {
			inner[year] = storage.QualityRowJSON{Qualitys: sortedIntKeys(row.Qualitys), Types: sortedStringKeys(row.Types), Languages: sortedStringKeys(row.Languages), CreateTime: row.CreateTime, UpdateTime: row.UpdateTime}
		}
		out[item.key] = inner
	}
	return out, nil
}

func qualityEligible(t storage.TorrentDetails, typ string) bool {
	types := asStringSlice(t["types"])
	if len(types) == 0 || containsString(types, "sport") || asInt(t["relased"]) == 0 {
		return false
	}
	if typ != "" && !containsString(types, typ) {
		return false
	}
	return true
}

func maxUpdateTime(m map[int]*QualityRow) time.Time {
	var out time.Time
	for _, v := range m {
		if v.UpdateTime.After(out) {
			out = v.UpdateTime
		}
	}
	return out
}

func mapCategory(isSerial int, cat string) int {
	if isSerial != 0 || cat == "" {
		return isSerial
	}
	if strings.Contains(cat, "5020") || strings.Contains(cat, "2010") {
		return 3
	}
	if strings.Contains(cat, "5080") {
		return 4
	}
	if strings.Contains(cat, "5070") {
		return 5
	}
	if strings.HasPrefix(cat, "20") {
		return 1
	}
	if strings.HasPrefix(cat, "50") {
		return 2
	}
	return isSerial
}

var (
	rqnum3         = regexp.MustCompile(`^([^a-zA-Z]+) ([^а-яА-Я]+) ([0-9]{4})$`)
	rqnum2YearOnly = regexp.MustCompile(`^([^a-zA-Z]+) ((19|20)[0-9]{2})$`)
	rqnum2         = regexp.MustCompile(`^([^a-zA-Z]+) ([^а-яА-Я]+)$`)
	rqnumToken     = regexp.MustCompile(`[a-zA-Z0-9]{2}`)
	seasonLike     = regexp.MustCompile(`(?i) (сезон|сери(и|я|й))`)
)

func parseRqNum(query string) (title, titleOriginal string, year int, ok, reject bool) {
	if m := rqnum3.FindStringSubmatch(query); len(m) > 0 {
		if rqnumToken.MatchString(m[2]) {
			y, _ := strconv.Atoi(m[3])
			return m[1], m[2], y, true, false
		}
	}
	if rqnum2YearOnly.MatchString(query) {
		return "", "", 0, false, true
	}
	if m := rqnum2.FindStringSubmatch(query); len(m) > 0 {
		if rqnumToken.MatchString(m[2]) {
			return m[1], m[2], 0, true, false
		}
	}
	return "", "", 0, false, false
}

func matchJackettExact(t storage.TorrentDetails, isSerial, year int) bool {
	types := asStringSlice(t["types"])
	has := func(want ...string) bool { return hasAny(types, want...) }
	released := asInt(t["relased"])
	switch isSerial {
	case 1:
		if !has("movie", "multfilm", "anime", "documovie") || seasonLike.MatchString(asString(t["title"])) {
			return false
		}
		if year > 0 {
			return released == year || released == year-1 || released == year+1
		}
		return true
	case 2:
		if !has("serial", "multserial", "anime", "docuserial", "tvshow") {
			return false
		}
		if year > 0 {
			return released >= year-1
		}
		return true
	case 3:
		if !has("tvshow") {
			return false
		}
		if year > 0 {
			return released >= year-1
		}
		return true
	case 4:
		if !has("docuserial", "documovie") {
			return false
		}
		if year > 0 {
			return released >= year-1
		}
		return true
	case 5:
		if !has("anime") {
			return false
		}
		if year > 0 {
			return released >= year-1
		}
		return true
	default:
		if year > 0 {
			if has("movie", "multfilm", "documovie") {
				return released == year || released == year-1 || released == year+1
			}
			return released >= year-1
		}
		return true
	}
}

func matchJackettSearch(t storage.TorrentDetails, isSerial, year int) bool {
	types := asStringSlice(t["types"])
	has := func(want ...string) bool { return hasAny(types, want...) }
	released := asInt(t["relased"])
	switch isSerial {
	case 1:
		if !has("movie", "multfilm", "anime", "documovie") {
			return false
		}
		if year > 0 {
			return released == year || released == year-1 || released == year+1
		}
		return true
	case 2:
		if !has("serial", "multserial", "anime", "docuserial", "tvshow") {
			return false
		}
		if year > 0 {
			return released >= year-1
		}
		return true
	case 3:
		if !has("tvshow") {
			return false
		}
		if year > 0 {
			return released >= year-1
		}
		return true
	case 4:
		if !has("docuserial", "documovie") {
			return false
		}
		if year > 0 {
			return released >= year-1
		}
		return true
	case 5:
		if !has("anime") {
			return false
		}
		if year > 0 {
			return released >= year-1
		}
		return true
	default:
		return matchJackettExact(t, isSerial, year)
	}
}

// RowsRelevant reports whether the index rows are a real answer to a search for
// one of `queries`, rather than a substring accident.
//
// The index matches by substring (search_name LIKE '%180%'), which is fine for
// long titles and wrong for everything else: a request for "180" is answered by
// "Veeam 13.0.1.180" and "WWE SmackDown #180" within milliseconds, the caller
// never learns that the trackers were not asked, and the client throws the rows
// away. So the index answer counts only when
//
//   - the query appears in one of the row's names as a whole word, and
//   - when the caller named a year, the row is from that year (±1). A row with
//     relased=0 cannot settle a search for 2011: those are exactly the fresh
//     rows a tracker hands out, and the strict re-read drops them anyway.
//
// A number needs one more thing: it has to open the name. "WWE SmackDown #180"
// and "One Friday Fights 180" are episodes that carry a number, not the film
// «180» — a whole word is not enough for a query that is only digits.
//
// Queries made of one-character words only are not judged at all — there is
// nothing to compare, and forcing a live lookup for them would be noise.
func RowsRelevant(rows []storage.TorrentDetails, year int, queries ...string) bool {
	want := make([]map[string]struct{}, 0, len(queries))
	for _, q := range queries {
		if set := nameTokenSet(q); len(set) > 0 {
			want = append(want, set)
		}
	}
	if len(want) == 0 {
		return true
	}
	for _, row := range rows {
		if year > 0 {
			relased := asInt(row["relased"])
			if relased < year-1 || relased > year+1 {
				continue
			}
		}
		got := nameTokenSet(asString(row["title"]) + " " + asString(row["name"]) + " " + asString(row["originalname"]))
		lead := leadingNameToken(row)
		for _, set := range want {
			for token := range set {
				if _, ok := got[token]; !ok {
					continue
				}
				if isNumericToken(token) && token != lead {
					continue
				}
				return true
			}
		}
	}
	return false
}

var queryStopWords = map[string]struct{}{
	"the": {}, "a": {}, "an": {}, "of": {}, "and": {}, "or": {}, "in": {}, "on": {}, "to": {},
	"и": {}, "в": {}, "во": {}, "на": {}, "с": {}, "со": {}, "по": {}, "для": {},
}

// RowMatchesQuery reports whether a row's names contain every meaningful word
// of the query. It is used to filter noisy search pages of trackers whose
// engine matches individual words or transliterations (UzTracker turns "The
// Green Mile" into a page of green dresses and Green Day): storing those rows
// as the answer to the query would pollute the index and hide the real match.
func RowMatchesQuery(row storage.TorrentDetails, query string) bool {
	list := nameTokenList(query)
	want := make(map[string]struct{}, len(list))
	for _, token := range list {
		if _, stop := queryStopWords[token]; stop {
			continue
		}
		want[token] = struct{}{}
	}
	if len(want) == 0 {
		for _, token := range list {
			want[token] = struct{}{}
		}
	}
	if len(want) == 0 {
		return true
	}
	got := nameTokenSet(asString(row["title"]) + " " + asString(row["name"]) + " " + asString(row["originalname"]))
	for token := range want {
		if _, ok := got[token]; !ok {
			return false
		}
	}
	return true
}

// leadingNameToken is the first word of the row's name (the original one when
// the localised name has none), i.e. the word a numbered title starts with.
func leadingNameToken(row storage.TorrentDetails) string {
	for _, field := range []string{"name", "originalname"} {
		if list := nameTokenList(asString(row[field])); len(list) > 0 {
			return list[0]
		}
	}
	return ""
}

func isNumericToken(token string) bool {
	if token == "" {
		return false
	}
	for _, r := range token {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

// nameTokenSet splits a title into the words a search can be matched against.
// A dot between two digits stays inside the word — "13.0.1.180" is one token,
// not four — so "180" cannot be spelled out of a version number. Single-letter
// tokens are dropped: they match everything and mean nothing.
func nameTokenSet(s string) map[string]struct{} {
	list := nameTokenList(s)
	out := make(map[string]struct{}, len(list))
	for _, token := range list {
		out[token] = struct{}{}
	}
	return out
}

// nameTokenList is nameTokenSet as a slice, in the order the words appear.
func nameTokenList(s string) []string {
	var out []string
	var cur []rune
	flush := func() {
		if len(cur) >= 2 {
			out = append(out, strings.ReplaceAll(string(cur), "ё", "е"))
		}
		cur = cur[:0]
	}
	runes := []rune(strings.ToLower(s))
	for i, r := range runes {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			cur = append(cur, r)
		case r == '.' && len(cur) > 0 && unicode.IsDigit(cur[len(cur)-1]) &&
			i+1 < len(runes) && unicode.IsDigit(runes[i+1]):
			cur = append(cur, r)
		default:
			flush()
		}
	}
	flush()
	return out
}

func orderTorrentValues(m map[string]storage.TorrentDetails) []storage.TorrentDetails {
	out := make([]storage.TorrentDetails, 0, len(m))
	for _, t := range m {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool {
		ti := torrentTime(out[i], "createTime")
		tj := torrentTime(out[j], "createTime")
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		isi := strings.EqualFold(asString(out[i]["trackerName"]), "selezen")
		isj := strings.EqualFold(asString(out[j]["trackerName"]), "selezen")
		if isi != isj {
			return !isi
		}
		return asString(out[i]["trackerName"]) < asString(out[j]["trackerName"])
	})
	return out
}

// MergeDuplicateMagnets folds records that carry the same info-hash into one
// item: tracker names are joined, announce lists united, the highest seeder
// count kept. Both storage backends call it — the file store because one
// torrent can live in two buckets, PostgreSQL because a bucket read hands out
// one record per tracker url (pgdb.OpenRead).
func MergeDuplicateMagnets(items []storage.TorrentDetails) []storage.TorrentDetails {
	return mergeDuplicateMagnets(items)
}

func mergeDuplicateMagnets(items []storage.TorrentDetails) []storage.TorrentDetails {
	temp := make(map[string]struct {
		torrent      storage.TorrentDetails
		title        string
		name         string
		announceURLs []string
	}, len(items))
	order := make([]string, 0, len(items))
	for _, torrent := range items {
		hex, name, announces := parseMagnet(asString(torrent["magnet"]))
		if hex == "" {
			continue
		}
		if _, ok := temp[hex]; !ok {
			entry := struct {
				torrent      storage.TorrentDetails
				title        string
				name         string
				announceURLs []string
			}{torrent: cloneTorrent(torrent), name: name, announceURLs: append([]string{}, announces...)}
			if strings.EqualFold(asString(torrent["trackerName"]), "kinozal") {
				entry.title = asString(torrent["title"])
			}
			temp[hex] = entry
			order = append(order, hex)
			continue
		}
		entry := temp[hex]
		trackerName := asString(entry.torrent["trackerName"])
		curTracker := asString(torrent["trackerName"])
		if !strings.Contains(trackerName, curTracker) {
			entry.torrent["trackerName"] = trackerName + ", " + curTracker
		}
		if entry.name == "" && name != "" {
			entry.name = name
			entry.torrent["magnet"] = buildMagnet(hex, entry.name, entry.announceURLs)
		}
		if len(announces) > 0 {
			entry.announceURLs = append(entry.announceURLs, announces...)
			entry.torrent["magnet"] = buildMagnet(hex, entry.name, entry.announceURLs)
		}
		if strings.EqualFold(curTracker, "kinozal") {
			entry.title = asString(torrent["title"])
		}
		mergeStringSliceField(entry.torrent, torrent, "voices")
		mergeStringSliceField(entry.torrent, torrent, "languages")
		if !strings.EqualFold(curTracker, "selezen") {
			if asInt(torrent["sid"]) > asInt(entry.torrent["sid"]) {
				entry.torrent["sid"] = asInt(torrent["sid"])
			}
			if asInt(torrent["pir"]) > asInt(entry.torrent["pir"]) {
				entry.torrent["pir"] = asInt(torrent["pir"])
			}
		}
		if torrentTime(torrent, "createTime").After(torrentTime(entry.torrent, "createTime")) {
			entry.torrent["createTime"] = torrent["createTime"]
		}
		updateMergedTitle(entry.torrent, entry.title)
		temp[hex] = entry
	}
	out := make([]storage.TorrentDetails, 0, len(temp))
	for _, hex := range order {
		out = append(out, temp[hex].torrent)
	}
	return out
}

func updateMergedTitle(t storage.TorrentDetails, title string) {
	if strings.TrimSpace(title) == "" {
		return
	}
	result := title
	voices := asStringSlice(t["voices"])
	if len(voices) > 0 {
		result += " | " + strings.Join(uniqueStrings(voices), " | ")
	}
	t["title"] = result
}

func mergeStringSliceField(dst, src storage.TorrentDetails, key string) {
	existing := asStringSlice(dst[key])
	incoming := asStringSlice(src[key])
	if len(incoming) == 0 {
		return
	}
	dst[key] = uniqueStrings(append(existing, incoming...))
}

func parseMagnet(raw string) (hex, name string, announces []string) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", "", nil
	}
	q := u.Query()
	for _, xt := range q["xt"] {
		if strings.HasPrefix(strings.ToLower(xt), "urn:btih:") {
			hex = strings.ToUpper(strings.TrimSpace(xt[len("urn:btih:"):]))
			break
		}
	}
	name = q.Get("dn")
	announces = uniqueStrings(append([]string{}, q["tr"]...))
	return
}

func buildMagnet(hex, name string, announces []string) string {
	if hex == "" {
		return ""
	}
	magnet := "magnet:?xt=urn:btih:" + strings.ToLower(hex)
	if name != "" {
		magnet += "&dn=" + url.QueryEscape(name)
	}
	for _, announce := range uniqueStrings(announces) {
		if announce == "" {
			continue
		}
		magnet += "&tr=" + url.QueryEscape(announce)
	}
	return magnet
}

func filterTorrentResults(items []storage.TorrentDetails, p storage.TorrentsParams) []storage.TorrentDetails {
	filtered := make([]storage.TorrentDetails, 0, len(items))
	for _, item := range items {
		if p.Tracker != "" && !trackerNameMatchesList(asString(item["trackerName"]), p.Tracker) {
			continue
		}
		if p.Relased > 0 && asInt(item["relased"]) != p.Relased {
			continue
		}
		if p.Quality > 0 && asInt(item["quality"]) != p.Quality {
			continue
		}
		if p.VideoType != "" && asString(item["videotype"]) != p.VideoType {
			continue
		}
		if p.Voice != "" && !containsString(asStringSlice(item["voices"]), p.Voice) {
			continue
		}
		if p.Season > 0 && !containsInt(anyToIntSlice(item["seasons"]), p.Season) {
			continue
		}
		filtered = append(filtered, item)
	}
	switch p.Sort {
	case "sid":
		sort.Slice(filtered, func(i, j int) bool { return asInt(filtered[i]["sid"]) > asInt(filtered[j]["sid"]) })
	case "pir":
		sort.Slice(filtered, func(i, j int) bool { return asInt(filtered[i]["pir"]) > asInt(filtered[j]["pir"]) })
	case "size":
		sort.Slice(filtered, func(i, j int) bool { return asFloat(filtered[i]["size"]) > asFloat(filtered[j]["size"]) })
	case "create":
		sort.Slice(filtered, func(i, j int) bool {
			return torrentTime(filtered[i], "createTime").After(torrentTime(filtered[j], "createTime"))
		})
	case "update":
		sort.Slice(filtered, func(i, j int) bool {
			return torrentTime(filtered[i], "updateTime").After(torrentTime(filtered[j], "updateTime"))
		})
	}
	return filtered
}

func trackerAllowed(cfg app.Config, name string) bool {
	if len(cfg.SyncTrackers) > 0 && !containsStringFold(cfg.SyncTrackers, name) {
		return false
	}
	if len(cfg.DisableTrackers) > 0 && containsStringFold(cfg.DisableTrackers, name) {
		return false
	}
	return true
}

// trackerNameMatchesList checks whether any comma-separated tracker part of a
// stored trackerName matches one of the requested names (case-insensitive).
func trackerNameMatchesList(stored, requested string) bool {
	want := make(map[string]bool)
	for _, raw := range strings.Split(requested, ",") {
		if name := strings.ToLower(strings.TrimSpace(raw)); name != "" {
			want[name] = true
		}
	}
	if len(want) == 0 {
		return true
	}
	for _, part := range strings.Split(stored, ",") {
		if want[strings.ToLower(strings.TrimSpace(part))] {
			return true
		}
	}
	return false
}

func limitReads(cfg app.Config) bool {
	return cfg.MaxReadFile > 0
}

func limitKeysMap(cfg app.Config, keys map[string]struct{}) []string {
	out := make([]string, 0, len(keys))
	for key := range keys {
		out = append(out, key)
	}
	if limitReads(cfg) && len(out) > cfg.MaxReadFile {
		out = out[:cfg.MaxReadFile]
	}
	return out
}

func containsString(vals []string, want string) bool {
	for _, v := range vals {
		if v == want {
			return true
		}
	}
	return false
}
func containsStringFold(vals []string, want string) bool {
	for _, v := range vals {
		if strings.EqualFold(v, want) {
			return true
		}
	}
	return false
}
func containsInt(vals []int, want int) bool {
	for _, v := range vals {
		if v == want {
			return true
		}
	}
	return false
}
func uniqueStrings(vals []string) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(vals))
	for _, v := range vals {
		if v == "" {
			continue
		}
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}
func sortedIntKeys(m map[int]struct{}) []int {
	out := make([]int, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Ints(out)
	return out
}
func sortedStringKeys(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
func makeStringSet(vals []string) map[string]struct{} {
	out := map[string]struct{}{}
	for _, v := range vals {
		if v != "" {
			out[v] = struct{}{}
		}
	}
	return out
}
func hasAny(hay []string, want ...string) bool {
	set := makeStringSet(hay)
	for _, v := range want {
		if _, ok := set[v]; ok {
			return true
		}
	}
	return false
}
func anyToIntSlice(v any) []int {
	switch x := v.(type) {
	case []any:
		out := make([]int, 0, len(x))
		for _, it := range x {
			out = append(out, asInt(it))
		}
		return out
	case []int:
		return x
	default:
		return nil
	}
}
func asFloat(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case json.Number:
		f, _ := x.Float64()
		return f
	case string:
		f, _ := strconv.ParseFloat(x, 64)
		return f
	default:
		return 0
	}
}
func cloneTorrent(src storage.TorrentDetails) storage.TorrentDetails {
	dst := storage.TorrentDetails{}
	for k, v := range src {
		switch vv := v.(type) {
		case []any:
			cp := make([]any, len(vv))
			copy(cp, vv)
			dst[k] = cp
		case []string:
			cp := make([]string, len(vv))
			copy(cp, vv)
			dst[k] = cp
		case []int:
			cp := make([]int, len(vv))
			copy(cp, vv)
			dst[k] = cp
		default:
			dst[k] = v
		}
	}
	return dst
}

func SearchWith(src storage.BucketSource, query, title, titleOriginal string, year, isSerial int) ([]storage.TorrentDetails, error) {
	return SearchWithContext(context.Background(), src, query, title, titleOriginal, year, isSerial)
}

func SearchWithContext(ctx context.Context, src storage.BucketSource, query, title, titleOriginal string, year, isSerial int) ([]storage.TorrentDetails, error) {
	ctx, cancel := WithTimeout(ctx, src.GetConfig())
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	torrents := make(map[string]storage.TorrentDetails, 64)
	add := func(t storage.TorrentDetails) {
		url := asString(t["url"])
		if url == "" {
			return
		}
		if prev, ok := torrents[url]; ok {
			if torrentTime(t, "updateTime").After(torrentTime(prev, "updateTime")) {
				torrents[url] = t
			}
			return
		}
		torrents[url] = t
	}
	if title != "" || titleOriginal != "" {
		n := core.SearchName(title)
		o := core.SearchName(titleOriginal)
		keys := matchingKeysContext(ctx, src, []string{n, o}, false, 0)
		buckets, err := src.OpenReadMany(ctx, keyList(keys))
		if err != nil {
			return nil, err
		}
		for key := range keys {
			bucket := buckets[key]
			for _, t := range bucket {
				sn := asString(t["_sn"])
				if sn == "" {
					sn = core.SearchName(asString(t["name"]))
				}
				so := asString(t["_so"])
				if so == "" {
					so = core.SearchName(asString(t["originalname"]))
				}
				if (n != "" && sn == n) || (o != "" && so == o) {
					if matchSerialAndYear(t, isSerial, year) {
						add(t)
					}
				}
			}
		}
	} else if strings.TrimSpace(query) != "" && len(strings.TrimSpace(query)) > 1 {
		s := core.SearchName(query)
		keys := matchingKeysContext(ctx, src, []string{s}, false, 0)
		if len(keys) == 0 {
			keys = matchingKeysContext(ctx, src, []string{s}, true, 0)
		}
		buckets, err := src.OpenReadMany(ctx, keyList(keys))
		if err != nil {
			return nil, err
		}
		for key := range keys {
			bucket := buckets[key]
			for _, t := range bucket {
				if strings.Contains(asString(t["title"]), " КПК") {
					continue
				}
				if matchSerialAndYear(t, isSerial, year) {
					add(t)
				}
			}
		}
	}
	out := make([]storage.TorrentDetails, 0, len(torrents))
	for _, t := range torrents {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool {
		ti := torrentTime(out[i], "createTime")
		tj := torrentTime(out[j], "createTime")
		if ti.Equal(tj) {
			return asString(out[i]["trackerName"]) < asString(out[j]["trackerName"])
		}
		return ti.After(tj)
	})
	return out, nil
}

func matchSerialAndYear(t storage.TorrentDetails, isSerial, year int) bool {
	types := asStringSlice(t["types"])
	if len(types) == 0 {
		return false
	}
	released := asInt(t["relased"])
	has := func(want ...string) bool {
		set := map[string]struct{}{}
		for _, v := range types {
			set[v] = struct{}{}
		}
		for _, v := range want {
			if _, ok := set[v]; ok {
				return true
			}
		}
		return false
	}
	switch isSerial {
	case 1:
		if !has("movie", "multfilm", "anime", "documovie") {
			return false
		}
		if year > 0 && !(released == year || released == year-1 || released == year+1) {
			return false
		}
	case 2:
		if !has("serial", "multserial", "anime", "docuserial", "tvshow") {
			return false
		}
		if year > 0 && !(released >= year-1) {
			return false
		}
	case 3:
		if !has("tvshow") {
			return false
		}
		if year > 0 && !(released >= year-1) {
			return false
		}
	case 4:
		if !has("docuserial", "documovie") {
			return false
		}
		if year > 0 && !(released >= year-1) {
			return false
		}
	case 5:
		if !has("anime") {
			return false
		}
		if year > 0 && !(released >= year-1) {
			return false
		}
	default:
		if year > 0 {
			if has("movie", "multfilm", "documovie") {
				if !(released == year || released == year-1 || released == year+1) {
					return false
				}
			} else if !(released >= year-1) {
				return false
			}
		}
	}
	return true
}

func torrentTime(t storage.TorrentDetails, key string) time.Time {
	return storage.TorrentTime(t, key)
}
