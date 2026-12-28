package bitru

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"log"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"jacorange/app"
	"jacorange/core"
	"jacorange/cron/common"
	"jacorange/internal/convert"
	"jacorange/search"
	"jacorange/storage"
)

const trackerName = "bitru"

const (
	bitruDownloadAttempts = 3
	bitruLiveSearchRows   = 4
)

var (
	// Bitru answers rapid download.php requests with HTTP 404 and the page
	// "Чуть помедленнее!". Three seconds between requests passes consistently.
	// Variables so tests can disable the sleeps.
	bitruRequestGap     = 3 * time.Second
	bitruRateLimitRetry = 3 * time.Second
)

var errBitruRateLimited = errors.New("bitru rate limited")

var (
	rowSplitRe       = regexp.MustCompile(`(?i)<div class="b-title"`)
	cleanSpaceRe     = regexp.MustCompile(`[\n\r\t\x{00A0} ]+`)
	detailsURLRe     = regexp.MustCompile(`(?i)href="(details\.php\?id=[0-9]+)"`)
	titleRe          = regexp.MustCompile(`(?i)<div class="it-title">([^<]+)</div>`)
	sidRe            = regexp.MustCompile(`(?i)<span class="b-seeders">([0-9]+)</span>`)
	pirRe            = regexp.MustCompile(`(?i)<span class="b-leechers">([0-9]+)</span>`)
	sizeNameRe       = regexp.MustCompile(`(?i)title="Размер">([^<]+)</td>`)
	dateRe           = regexp.MustCompile(`(?i)<div class="ellips"><span>([0-9]{2}) ([^ ]+) ([0-9]{4}) в ([0-9]{2}:[0-9]{2}) от <a`)
	yearMain4Re      = regexp.MustCompile(`^([^/\(]+) / [^/]+ / [^/]+ / ([^/\(]+) \(([0-9]{4})\)`)
	yearMain3Re      = regexp.MustCompile(`^([^/\(]+) / [^/]+ / ([^/\(]+) \(([0-9]{4})\)`)
	yearMain2Re      = regexp.MustCompile(`^([^/\(]+) / ([^/\(]+) \(([0-9]{4})\)`)
	yearOnlyRe       = regexp.MustCompile(`^([^/\(]+) \(([0-9]{4})\)`)
	serialSeason3Re  = regexp.MustCompile(`^([^/\(]+) [0-9\-]+ сезон [^/]+ / [^/]+ / ([^/\(]+) \(([0-9]{4})(\)|-)`)
	serialSeason2Re  = regexp.MustCompile(`^([^/\(]+) / [^/]+ / ([^/\(]+) \(([0-9]{4})(\)|-)`)
	serialSeason1Re  = regexp.MustCompile(`^([^/\(]+) [0-9\-]+ сезон [^/]+ / ([^/\(]+) \(([0-9]{4})(\)|-)`)
	serialSeasonRuRe = regexp.MustCompile(`^([^/\(]+) [0-9\-]+ сезон \([^\)]+\) +\(([0-9]{4})(\)|-)`)
	serialPlainRe    = regexp.MustCompile(`^([^/\(]+) \([^\)]+\) +\(([0-9]{4})(\)|-)`)
	downloadIDRe     = regexp.MustCompile(`id=([0-9]+)`)
)

type Task struct {
	UpdateTime string `json:"updateTime"`
	Page       int    `json:"page"`
	// Cycle bookkeeping; embedded so the stored map stays flat.
	core.CycleFields
}

func (t Task) UpdatedToday() bool {
	if strings.TrimSpace(t.UpdateTime) == "" {
		return false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05", "2006-01-02"} {
		if tm, err := time.Parse(layout, t.UpdateTime); err == nil {
			now := time.Now().UTC()
			return tm.UTC().Year() == now.Year() && tm.UTC().YearDay() == now.YearDay()
		}
	}
	return false
}

func (t *Task) MarkToday() { t.UpdateTime = time.Now().UTC().Format(time.RFC3339Nano) }

type ParseResult struct {
	Status      string         `json:"status"`
	Fetched     int            `json:"fetched"`
	Added       int            `json:"added"`
	Updated     int            `json:"updated"`
	Skipped     int            `json:"skipped"`
	Failed      int            `json:"failed"`
	PerCategory map[string]int `json:"by_category"`
}

type Parser struct {
	Config     app.Config
	liveConfig atomic.Pointer[app.Config]
	DB         storage.Store
	DataDir    string
	Fetcher    *core.Fetcher

	mu sync.Mutex
	// One flag for Parse and ParseAllTask, not one each. With a guard apiece
	// both swept at once — parsealltask is scheduled every few minutes while a
	// full sweep runs for hours — so two runs drove the same session, the same
	// login path and the same rate limit at the tracker.
	busy        bool
	latestMu    sync.Mutex
	tasks       map[string][]Task
	rateMu      sync.Mutex
	lastRequest time.Time
	loginMu     sync.Mutex
	gate        *core.LoginGate
	cookieMu    sync.Mutex
	cookie      string
	cookieT     time.Time
	domain      string
	rateLimited atomic.Bool
}

func New(cfg app.Config, db storage.Store, dataDir string) *Parser {
	p := &Parser{
		Config:  cfg,
		DB:      db,
		DataDir: dataDir,
		Fetcher: core.NewFetcher(cfg),
		tasks:   map[string][]Task{},
		gate:    core.NewLoginGate(trackerName),
		domain:  core.DomainFromHost(cfg.Bitru.Host),
	}
	_ = p.loadTasks()
	if saved, savedT := core.DefaultSessionStore().LoadAuth(p.domain); saved != "" {
		p.cookie = saved
		p.cookieT = savedT
		log.Printf("bitru: loaded saved cookie from disk (age=%s)", time.Since(savedT).Round(time.Second))
	}
	return p
}

func (p *Parser) Parse(ctx context.Context, page int) (ParseResult, error) {
	p.mu.Lock()
	if p.busy {
		p.mu.Unlock()
		return ParseResult{Status: "work"}, nil
	}
	p.busy = true
	p.mu.Unlock()
	defer func() { p.mu.Lock(); p.busy = false; p.mu.Unlock() }()
	if isDisabled(p.config().DisableTrackers, trackerName) {
		return ParseResult{Status: "disabled"}, nil
	}
	p.rateLimited.Store(false)
	if page <= 0 {
		page = 1
	}
	res := ParseResult{Status: "ok", PerCategory: map[string]int{}}
	for _, cat := range []string{"movie", "serial"} {
		items, err := p.parsePage(ctx, cat, page)
		if err != nil {
			log.Printf("bitru: cat=%s error: %v", cat, err)
			continue // skip to next category
		}
		res.Fetched += len(items)
		res.PerCategory[cat] = len(items)
		if len(items) == 0 {
			continue
		}
		a, u, s, f, err := p.saveTorrents(ctx, items)
		if err != nil {
			return res, err
		}
		res.Added += a
		res.Updated += u
		res.Skipped += s
		res.Failed += f
		log.Printf("bitru: cat=%s fetched=%d added=%d skipped=%d failed=%d", cat, len(items), a, s, f)
		if p.rateLimited.Load() {
			break
		}
	}
	if p.rateLimited.Load() {
		res.Status = "rate_limited"
	}
	log.Printf("bitru: done fetched=%d added=%d skipped=%d failed=%d status=%s", res.Fetched, res.Added, res.Skipped, res.Failed, res.Status)
	return res, nil
}

func (p *Parser) UpdateTasksParse(ctx context.Context) (map[string][]Task, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.tasks == nil {
		p.tasks = map[string][]Task{}
	}
	for _, cat := range []string{"movie", "serial"} {
		htmlBody, err := p.fetchBrowse(ctx, cat, 1)
		if err != nil || htmlBody == "" {
			log.Printf("bitru: updatetasksparse cat=%s fetch failed: %v", cat, err)
			continue
		}
		maxPages, pagerLinks := pagerMaxPage(htmlBody, cat)
		log.Printf("bitru: updatetasksparse cat=%s detected maxPages=%d", cat, maxPages)
		// A rebuild must not shrink the map on a read it cannot vouch for.
		//
		// maxPages is *seeded* at 1, so "the pager said one page" and "the
		// pager was never there" are the same number — which is the hazard
		// core.PruneTaskPagesIfRead exists for, and this file used to be
		// listed as not needing it because it rebuilds instead of pruning.
		// Rebuilding from a bad read is worse, not better: it writes the bad
		// number in rather than trimming toward it.
		//
		// Measured on the production box 2026-11-13/14, with bitru's browser
		// solve failing: `movie pruned 2581 stale page tasks (was 2582, now
		// 1)` and `serial pruned 714 (was 715, now 1)` — 3295 page slots, the
		// whole sweep plan for both categories, destroyed by two fetches that
		// came back without a pager. Reproduced on a scratch instance the next
		// morning: `cat=serial detected maxPages=716` beside
		// `cat=movie detected maxPages=1`.
		if why := rebuildRefusal(len(p.tasks[cat]), pagerLinks > 0, detailsURLRe.MatchString(htmlBody)); why != "" {
			log.Printf("bitru: updatetasksparse cat=%s keeping %d page tasks — %s", cat, len(p.tasks[cat]), why)
			continue
		}
		// Rebuild the page list strictly from the freshly detected maxPages,
		// preserving only UpdateTime for pages that still exist. This drops
		// stale tasks (e.g. 2619-page leftovers from when the regex matched
		// the wrong category) so ParseAllTask doesn't keep iterating forever.
		existing := map[int]Task{}
		for _, t := range p.tasks[cat] {
			existing[t.Page] = t
		}
		merged := make([]Task, 0, maxPages)
		for page := 1; page <= maxPages; page++ {
			if t, ok := existing[page]; ok {
				merged = append(merged, t)
			} else {
				merged = append(merged, Task{Page: page})
			}
		}
		if dropped := len(p.tasks[cat]) - maxPages; dropped > 0 {
			log.Printf("bitru: updatetasksparse cat=%s pruned %d stale page tasks (was %d, now %d)", cat, dropped, len(p.tasks[cat]), maxPages)
		}
		p.tasks[cat] = merged
	}
	if err := p.saveTasksLocked(); err != nil {
		return nil, err
	}
	return cloneTasks(p.tasks), nil
}

// pagerMaxPage reads a category's highest page number out of a listing, and
// reports how many pagination links it actually matched — the caller needs the
// second number because "the pager said one page" and "no pager was found"
// are otherwise the same answer.
//
// Match pagination links scoped to the CURRENT category only — Go's
// previous regex used tmp=[^"]+ which would also catch links to other
// categories present on the page (sidebar, etc.) and inflate maxPages.
// Take the actual numerical maximum over all matches rather than the
// first one (HTML order is not guaranteed to put the highest page link
// first; some templates list "1 2 3 ... last" and others "last ... 3 2 1").
//
// `&(?:amp;)?` is load-bearing, and its absence is what destroyed the
// map. bitru is browser-only whenever its clearance cannot be replayed
// — which is most of the time — and a browser body is the *serialised
// DOM*, where an href's ampersand comes back as the entity. Measured
// 2026-11-14 on the same page in the same minute: the rendered body
// carries `browse.php?tmp=movie&amp;page=` 17 times and
// `…&page=` zero times, with page links up to 2584, and the old regex
// matched **0** of them — so maxPages fell back to its seed of 1.
// That is the whole mechanism behind
// `movie pruned 2581 stale page tasks (was 2582, now 1)`: the pager was
// there and unreadable, not absent.
//
// It also explains why only one category died at a time. On the
// production box at 07:36:32 both ran in the same second — `movie`
// read the solve's rendered body and reported 1, `serial` came over the
// raw-HTTP replay and reported 716. Same template, same second,
// opposite answers, decided purely by transport.
//
// korsars, mazepa and leproduction already spell their pagers this way;
// this one was the outlier.
//
// The trailing `</a></div>` is gone too. It anchored the match to the
// *last* pager link, which made the "take the maximum over all matches"
// loop below pointless and the whole read hostage to whatever the
// template puts after that link. Dropping it is safe because the
// capture demands digits immediately after `">`: the "next" link
// (`» `) carries attributes between the href and the `>`, and the
// ellipsis link's text is not numeric.
func pagerMaxPage(htmlBody, cat string) (maxPages, links int) {
	catEsc := regexp.QuoteMeta(cat)
	catRe := core.CachedRegex(`(?i)<a href="browse\.php\?tmp=` + catEsc + `&(?:amp;)?page=[^"]+">([0-9]+)</a>`)
	matches := catRe.FindAllStringSubmatch(htmlBody, -1)
	maxPages = 1
	for _, m := range matches {
		if len(m) > 1 {
			if n, _ := strconv.Atoi(strings.TrimSpace(m[1])); n > maxPages {
				maxPages = n
			}
		}
	}
	return maxPages, len(matches)
}

// rebuildRefusal reports why a freshly read page may not be used to rebuild a
// category's page list, or "" when it may.
//
// Two pieces of evidence, neither of them the pager — reading the pager to
// decide whether to trust the pager is circular:
//
//   - isListing: the body carries at least one `details.php?id=` link, the
//     same marker parsePage already trusts for a row. A Cloudflare
//     interstitial, a 403 page and a login wall all have none, and all three
//     arrive as HTTP 200 with a body, so the fetch succeeding proves nothing.
//   - pagerWasRead: at least one pagination link matched. Without this a
//     listing whose pager markup changed would still collapse the map to one
//     page, which is the same catastrophe by another route.
//
// A genuine single-page category has no pagination links, so it is allowed
// through only while the map is already at most one page. The cost of that is
// stated plainly: a category that really does shrink from hundreds of pages to
// one keeps its stale slots, and the sweep pays a fetch per ghost page. That
// is this codebase's standing trade — a map that stays too long, never a sweep
// that loses its plan — and the log line names it so it is visible rather than
// silent.
func rebuildRefusal(have int, pagerWasRead, isListing bool) string {
	switch {
	case !isListing:
		return "the body is not a bitru listing (no details.php rows), so its page count is not evidence of anything"
	case !pagerWasRead && have > 1:
		return "the listing carried no pagination links at all, which cannot be told from a pager that stopped matching"
	}
	return ""
}

// beginCycleLocked opens (or rotates) the sweep cycle. Caller holds p.mu.
func (p *Parser) beginCycleLocked() (*core.ParseAllCycle, int, int) {
	slots, keys := core.CycleSlotsFromMap[Task](p.tasks, func(t Task) int { return t.Page })
	cycle, pending := core.BeginParseAllCycle(
		core.ParseAllCyclePath(p.DataDir, trackerName),
		core.MapFingerprint(keys),
		slots,
		func(i int) bool { return slots[i].(*Task).UpdatedToday() },
		true,
	)
	if pending != len(slots) {
		_ = p.saveTasksLocked()
	}
	return cycle, pending, len(slots)
}

// settle records one page's outcome. A failure spends its budget instead of
// settling the page, so a transient error is retried while a permanently
// broken page cannot hold the cycle open forever.
func (p *Parser) settle(cycle *core.ParseAllCycle, key string, page int, ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.tasks[key] {
		if p.tasks[key][i].Page == page {
			if core.NoteParseAllAttempt(trackerName, &p.tasks[key][i], cycle, ok) && ok {
				p.tasks[key][i].MarkToday()
			}
		}
	}
	_ = p.saveTasksLocked()
}

func (p *Parser) ParseAllTask(ctx context.Context, force bool) (string, error) {
	p.mu.Lock()
	if p.busy {
		p.mu.Unlock()
		return "work", nil
	}
	p.busy = true
	snapshot := cloneTasks(p.tasks)
	p.mu.Unlock()
	defer func() { p.mu.Lock(); p.busy = false; p.mu.Unlock() }()
	p.rateLimited.Store(false)

	if len(snapshot) == 0 {
		log.Printf("bitru: parsealltask — tasks empty, running updatetasksparse first")
		if _, err := p.UpdateTasksParse(ctx); err != nil {
			return "", err
		}
		p.mu.Lock()
		snapshot = cloneTasks(p.tasks)
		p.mu.Unlock()
	}

	// Opened against p.tasks rather than the snapshot: the first run stamps
	// the day's existing progress into the cycle, and that must be persisted
	// before the snapshot is taken.
	p.mu.Lock()
	cycle, pendingAtStart, cycleTotal := p.beginCycleLocked()
	snapshot = cloneTasks(p.tasks)
	p.mu.Unlock()

	totalPages := 0
	for _, tasks := range snapshot {
		totalPages += len(tasks)
	}
	processed, fetched, added, updated, skipped, failed, errs := 0, 0, 0, 0, 0, 0, 0
	for cat, tasks := range snapshot {
		for _, task := range tasks {
			if !force && !core.PendingInCycle(&task, cycle) {
				skipped++
				continue
			}
			if p.config().Bitru.ParseDelay > 0 {
				select {
				case <-ctx.Done():
					return "", ctx.Err()
				case <-time.After(time.Duration(p.config().Bitru.ParseDelay) * time.Millisecond):
				}
			}
			items, err := p.parsePage(ctx, cat, task.Page)
			if err != nil {
				log.Printf("bitru: parsealltask cat=%s page=%d error: %v", cat, task.Page, err)
				// See the same branch in cron/rutracker: a refusal this process
				// made itself never reached the network, so it is no evidence
				// that the page is broken and must not spend the cycle's
				// failure budget. bitru produced zero records across the whole
				// night of 2026-11-15/16 on exactly this path. A rejected login
				// is likewise not this page's fault.
				if !errors.Is(err, core.ErrFlareCooldown) && !errors.Is(err, core.ErrNotAuthorized) {
					p.settle(cycle, cat, task.Page, false)
				}
				errs++
				continue
			}
			processed++
			if len(items) == 0 {
				log.Printf("bitru: parsealltask cat=%s page=%d empty (settling)", cat, task.Page)
				p.settle(cycle, cat, task.Page, true)
				continue
			}
			a, u, s, f, err := p.saveTorrents(ctx, items)
			if err != nil {
				log.Printf("bitru: parsealltask cat=%s page=%d save error: %v", cat, task.Page, err)
				errs++
				continue
			}
			fetched += len(items)
			added += a
			updated += u
			skipped += s
			failed += f
			log.Printf("bitru: parsealltask cat=%s page=%d fetched=%d added=%d skipped=%d failed=%d", cat, task.Page, len(items), a, s, f)
			p.settle(cycle, cat, task.Page, true)
			if p.rateLimited.Load() {
				break
			}
		}
		if p.rateLimited.Load() {
			break
		}
	}
	p.mu.Lock()
	cycleSlots, _ := core.CycleSlotsFromMap[Task](p.tasks, func(t Task) int { return t.Page })
	pendingLeft := core.CountPendingInCycle(cycleSlots, cycle)
	p.mu.Unlock()
	log.Printf("bitru: parsealltask done processed=%d/%d fetched=%d added=%d updated=%d skipped=%d failed=%d errors=%d", processed, totalPages, fetched, added, updated, skipped, failed, errs)
	log.Printf("bitru: parsealltask cycle=%s pending=%d->%d/%d", cycle.CycleID, pendingAtStart, pendingLeft, cycleTotal)
	return "ok", nil
}

func (p *Parser) ParseLatest(ctx context.Context, pages int) (string, error) {
	p.latestMu.Lock()
	defer p.latestMu.Unlock()
	p.rateLimited.Store(false)
	if pages <= 0 {
		pages = 5
	}
	p.mu.Lock()
	snapshot := cloneTasks(p.tasks)
	p.mu.Unlock()

	if len(snapshot) == 0 {
		log.Printf("bitru: parselatest — tasks empty, running updatetasksparse first")
		if _, err := p.UpdateTasksParse(ctx); err != nil {
			return "", err
		}
		p.mu.Lock()
		snapshot = cloneTasks(p.tasks)
		p.mu.Unlock()
	}

	logLines := make([]string, 0)
	processed, fetched, added, updated, skipped, failed, errs := 0, 0, 0, 0, 0, 0, 0
	for cat, tasks := range snapshot {
		sort.Slice(tasks, func(i, j int) bool { return tasks[i].Page < tasks[j].Page })
		if len(tasks) > pages {
			tasks = tasks[:pages]
		}
		for _, task := range tasks {
			if p.config().Bitru.ParseDelay > 0 {
				select {
				case <-ctx.Done():
					return "", ctx.Err()
				case <-time.After(time.Duration(p.config().Bitru.ParseDelay) * time.Millisecond):
				}
			}
			items, err := p.parsePage(ctx, cat, task.Page)
			if err != nil {
				log.Printf("bitru: parselatest cat=%s page=%d error: %v", cat, task.Page, err)
				errs++
				continue
			}
			processed++
			if len(items) == 0 {
				log.Printf("bitru: parselatest cat=%s page=%d empty (marking today)", cat, task.Page)
				p.mu.Lock()
				for i := range p.tasks[cat] {
					if p.tasks[cat][i].Page == task.Page {
						p.tasks[cat][i].MarkToday()
					}
				}
				_ = p.saveTasksLocked()
				p.mu.Unlock()
				continue
			}
			a, u, s, f, err := p.saveTorrents(ctx, items)
			if err != nil {
				log.Printf("bitru: parselatest cat=%s page=%d save error: %v", cat, task.Page, err)
				errs++
				continue
			}
			fetched += len(items)
			added += a
			updated += u
			skipped += s
			failed += f
			log.Printf("bitru: parselatest cat=%s page=%d fetched=%d added=%d skipped=%d failed=%d", cat, task.Page, len(items), a, s, f)
			logLines = append(logLines, fmt.Sprintf("%s - %d", cat, task.Page))
			p.mu.Lock()
			for i := range p.tasks[cat] {
				if p.tasks[cat][i].Page == task.Page {
					p.tasks[cat][i].MarkToday()
				}
			}
			_ = p.saveTasksLocked()
			p.mu.Unlock()
			if p.rateLimited.Load() {
				break
			}
		}
		if p.rateLimited.Load() {
			break
		}
	}
	log.Printf("bitru: parselatest done processed=%d fetched=%d added=%d updated=%d skipped=%d failed=%d errors=%d", processed, fetched, added, updated, skipped, failed, errs)
	if len(logLines) == 0 {
		return "ok", nil
	}
	return strings.Join(logLines, "\n"), nil
}

func (p *Parser) parsePage(ctx context.Context, cat string, page int) ([]storage.TorrentDetails, error) {
	htmlBody, err := p.fetchBrowse(ctx, cat, page)
	if err != nil || htmlBody == "" || !strings.Contains(htmlBody, `id="logo"`) {
		return nil, err
	}
	return parsePageHTML(strings.TrimRight(p.config().Bitru.Host, "/"), cat, htmlBody, time.Now().UTC()), nil
}

func parsePageHTML(host, cat, htmlBody string, now time.Time) []storage.TorrentDetails {
	items := make([]storage.TorrentDetails, 0)
	for _, row := range rowSplitRe.Split(htmlBody, -1)[1:] {
		if item, ok := parseRowHTML(host, cat, row, now); ok {
			items = append(items, item)
		}
	}
	return items
}

func parseSearchHTML(host, htmlBody string, now time.Time) []storage.TorrentDetails {
	items := make([]storage.TorrentDetails, 0)
	for _, row := range rowSplitRe.Split(htmlBody, -1)[1:] {
		cat := "movie"
		lower := strings.ToLower(row)
		if strings.Contains(lower, "tmp=serial") || strings.Contains(lower, "сезон") || strings.Contains(lower, "серии") {
			cat = "serial"
		}
		if item, ok := parseRowHTML(host, cat, row, now); ok {
			items = append(items, item)
		}
	}
	return items
}

func parseRowHTML(host, cat, row string, now time.Time) (storage.TorrentDetails, bool) {
	if strings.TrimSpace(row) == "" || strings.Contains(row, ">Аниме</a>") || strings.Contains(row, ">Мульт") {
		return nil, false
	}
	match := func(re *regexp.Regexp, group int) string {
		m := re.FindStringSubmatch(row)
		if len(m) <= group {
			return ""
		}
		res := html.UnescapeString(strings.TrimSpace(m[group]))
		res = cleanSpaceRe.ReplaceAllString(res, " ")
		return strings.TrimSpace(res)
	}
	createTime := time.Time{}
	if strings.Contains(row, "<span>Сегодня") {
		createTime = now.UTC()
	} else if strings.Contains(row, "<span>Вчера") {
		createTime = now.UTC().AddDate(0, 0, -1)
	} else if m := dateRe.FindStringSubmatch(row); len(m) == 5 {
		createTime = parseBitruDate(m[1], m[2], m[3], m[4])
	}
	if createTime.IsZero() {
		return nil, false
	}
	urlPath := match(detailsURLRe, 1)
	title := match(titleRe, 1)
	sidRaw := match(sidRe, 1)
	pirRaw := match(pirRe, 1)
	sizeName := match(sizeNameRe, 1)
	if urlPath == "" || title == "" || sidRaw == "" || pirRaw == "" || sizeName == "" {
		return nil, false
	}
	name, original, relased := parseTitle(cat, title, row)
	if strings.TrimSpace(name) == "" {
		name = fallbackName(title)
	}
	if strings.TrimSpace(name) == "" {
		return nil, false
	}
	sid, _ := strconv.Atoi(sidRaw)
	pir, _ := strconv.Atoi(pirRaw)
	types := []string{cat}
	return storage.TorrentRecord{
		TrackerName:  trackerName,
		Types:        types,
		URL:          strings.TrimRight(host, "/") + "/" + strings.TrimLeft(urlPath, "/"),
		Title:        title,
		Sid:          sid,
		Pir:          pir,
		SizeName:     sizeName,
		Size:         parseSizeBytes(sizeName),
		CreateTime:   createTime.Format(time.RFC3339Nano),
		UpdateTime:   now.UTC().Format(time.RFC3339Nano),
		Name:         name,
		OriginalName: original,
		Relased:      relased,
		SearchName:   core.SearchName(name),
		SearchOrig:   core.SearchName(firstNonEmpty(original, name)),
	}.ToMap(), true
}

func parseTitle(cat, title, row string) (string, string, int) {
	title = strings.TrimSpace(title)
	if cat == "movie" {
		if m := yearMain4Re.FindStringSubmatch(title); len(m) > 3 {
			y, _ := strconv.Atoi(m[3])
			return strings.TrimSpace(m[1]), strings.TrimSpace(m[2]), y
		}
		if m := yearMain3Re.FindStringSubmatch(title); len(m) > 3 {
			y, _ := strconv.Atoi(m[3])
			return strings.TrimSpace(m[1]), strings.TrimSpace(m[2]), y
		}
		if m := yearMain2Re.FindStringSubmatch(title); len(m) > 3 {
			y, _ := strconv.Atoi(m[3])
			return strings.TrimSpace(m[1]), strings.TrimSpace(m[2]), y
		}
		if m := yearOnlyRe.FindStringSubmatch(title); len(m) > 2 {
			y, _ := strconv.Atoi(m[2])
			return strings.TrimSpace(m[1]), "", y
		}
	}
	if cat == "serial" {
		if strings.Contains(strings.ToLower(row), "сезон") {
			if m := serialSeason3Re.FindStringSubmatch(title); len(m) > 3 {
				y, _ := strconv.Atoi(m[3])
				return strings.TrimSpace(m[1]), strings.TrimSpace(m[2]), y
			}
			if m := serialSeason2Re.FindStringSubmatch(title); len(m) > 3 {
				y, _ := strconv.Atoi(m[3])
				return strings.TrimSpace(m[1]), strings.TrimSpace(m[2]), y
			}
			if m := serialSeason1Re.FindStringSubmatch(title); len(m) > 3 {
				y, _ := strconv.Atoi(m[3])
				return strings.TrimSpace(m[1]), strings.TrimSpace(m[2]), y
			}
			if m := serialSeasonRuRe.FindStringSubmatch(title); len(m) > 2 {
				y, _ := strconv.Atoi(m[2])
				return strings.TrimSpace(m[1]), "", y
			}
		} else if m := serialPlainRe.FindStringSubmatch(title); len(m) > 2 {
			y, _ := strconv.Atoi(m[2])
			return strings.TrimSpace(m[1]), "", y
		}
	}
	return "", "", 0
}

var (
	bitruFallbackRe = regexp.MustCompile(`(\[|\/|\(|\|)`)
	bitruSizeRe     = regexp.MustCompile(`(?i)([0-9]+(?:[\.,][0-9]+)?)\s*(TB|GB|MB|KB|ТБ|ГБ|МБ|КБ)`)
)

func fallbackName(title string) string {
	parts := bitruFallbackRe.Split(title, 2)
	if len(parts) == 0 {
		return ""
	}
	return strings.TrimSpace(parts[0])
}

func parseBitruDate(day, monWord, year, hm string) time.Time {
	months := map[string]string{"января": "01", "февраля": "02", "марта": "03", "апреля": "04", "мая": "05", "июня": "06", "июля": "07", "августа": "08", "сентября": "09", "октября": "10", "ноября": "11", "декабря": "12"}
	mon, ok := months[strings.ToLower(strings.TrimSpace(monWord))]
	if !ok {
		return time.Time{}
	}
	tm, err := time.Parse(time.RFC3339, fmt.Sprintf("%s-%s-%sT%s:00Z", strings.TrimSpace(year), mon, strings.TrimSpace(day), strings.TrimSpace(hm)))
	if err != nil {
		return time.Time{}
	}
	return tm.UTC()
}

func parseSizeBytes(v string) int64 {
	m := bitruSizeRe.FindStringSubmatch(strings.TrimSpace(v))
	if len(m) < 3 {
		return 0
	}
	n, _ := strconv.ParseFloat(strings.ReplaceAll(m[1], ",", "."), 64)
	switch strings.ToUpper(m[2]) {
	case "TB", "ТБ":
		return int64(n * 1024 * 1024 * 1024 * 1024)
	case "GB", "ГБ":
		return int64(n * 1024 * 1024 * 1024)
	case "MB", "МБ":
		return int64(n * 1024 * 1024)
	case "KB", "КБ":
		return int64(n * 1024)
	}
	return 0
}

func (p *Parser) saveTorrents(ctx context.Context, torrents []storage.TorrentDetails) (int, int, int, int, error) {
	return p.saveTorrentsWithOwner(ctx, torrents, storage.QuotaOwnerSweep)
}

func (p *Parser) saveTorrentsWithOwner(ctx context.Context, torrents []storage.TorrentDetails, owner string) (int, int, int, int, error) {
	added, updated, skipped, failed := 0, 0, 0, 0
	plog := core.NewParserLog(trackerName, filepath.Join(p.DB.DataDirPath(), "log"), p.config().LogParsers && p.config().Bitru.Log)
	bucketCache := make(map[string]map[string]storage.TorrentDetails, len(torrents))
	changed := make(map[string]time.Time, len(torrents))
	for _, incoming := range torrents {
		key := p.DB.KeyDb(asString(incoming["name"]), asString(incoming["originalname"]))
		if strings.TrimSpace(key) == "" || key == ":" {
			skipped++
			continue
		}
		bucket, ok := bucketCache[key]
		if !ok {
			loaded, err := p.DB.OpenReadOrEmpty(key)
			if err != nil {
				return added, updated, skipped, failed, err
			}
			bucket = loaded
			bucketCache[key] = bucket
		}
		urlv := strings.TrimSpace(asString(incoming["url"]))
		if urlv == "" {
			skipped++
			continue
		}
		existing, exists := bucket[urlv]
		needMagnet := !exists || strings.TrimSpace(asString(existing["title"])) != strings.TrimSpace(asString(incoming["title"])) || strings.TrimSpace(asString(existing["magnet"])) == ""
		if needMagnet {
			downloadURL := ""
			if m := downloadIDRe.FindStringSubmatch(urlv); len(m) == 2 {
				downloadURL = strings.TrimRight(p.config().Bitru.Host, "/") + "/download.php?id=" + m[1]
			}
			if downloadURL == "" {
				failed++
				continue
			}
			b, err := p.downloadAs(ctx, downloadURL, urlv, owner)
			if errors.Is(err, core.ErrRateLimited) {
				p.rateLimited.Store(true)
				plog.WriteFailed(urlv, asString(incoming["title"]))
				failed++
				break
			}
			magnet := ""
			if err == nil {
				magnet = core.TorrentBytesToMagnet(b)
			}
			if strings.TrimSpace(magnet) == "" {
				plog.WriteFailed(urlv, asString(incoming["title"]))
				failed++
				continue
			}
			incoming["magnet"] = magnet
		}
		var ex storage.TorrentDetails
		if exists {
			ex = existing
		}
		result := storage.MergeTorrent(ex, incoming, p.config().TracksAttempt)
		if !result.Changed {
			skipped++
			continue
		}
		bucket[urlv] = result.Torrent
		changed[key] = fileTime(result.Torrent)
		if !result.IsNew {
			plog.WriteUpdated(urlv, asString(incoming["title"]))
			updated++
		} else {
			plog.WriteAdded(urlv, asString(incoming["title"]))
			added++
		}
	}
	for key, when := range changed {
		if err := p.DB.SaveBucket(key, bucketCache[key], when); err != nil {
			return added, updated, skipped, failed, err
		}
	}
	return added, updated, skipped, failed, nil
}

func (p *Parser) getCookie() string {
	p.cookieMu.Lock()
	defer p.cookieMu.Unlock()
	return p.cookie
}

func (p *Parser) settings() app.TrackerSettings {
	s := p.config().Bitru
	if c := p.getCookie(); c != "" {
		s.Cookie = core.MergeCookieStrings(s.Cookie, c)
	}
	return s
}

func cookieValue(cookies, name string) string {
	for _, part := range strings.Split(cookies, ";") {
		part = strings.TrimSpace(part)
		k, v, ok := strings.Cut(part, "=")
		if ok && strings.TrimSpace(k) == name {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func hasBitruAuth(cookies string) bool {
	uid := cookieValue(cookies, "uid")
	return uid != "" && uid != "0" && cookieValue(cookies, "pass") != ""
}

func setCookiesFromHeaders(headers http.Header) string {
	parts := make([]string, 0, len(headers.Values("Set-Cookie")))
	for _, line := range headers.Values("Set-Cookie") {
		if kv := strings.SplitN(line, ";", 2)[0]; strings.TrimSpace(kv) != "" {
			parts = append(parts, strings.TrimSpace(kv))
		}
	}
	return strings.Join(parts, "; ")
}

func (p *Parser) invalidateCookie() {
	p.cookieMu.Lock()
	p.cookie = ""
	p.cookieT = time.Time{}
	p.cookieMu.Unlock()
	_ = core.DefaultSessionStore().DeleteAuth(p.domain)
}

func (p *Parser) ensureLogin(ctx context.Context) error {
	login := p.config().Bitru.Login
	if strings.TrimSpace(login.U) == "" || strings.TrimSpace(login.P) == "" {
		return nil
	}
	p.loginMu.Lock()
	defer p.loginMu.Unlock()
	if hasBitruAuth(p.settings().Cookie) {
		return nil
	}
	if p.gate != nil {
		if err := p.gate.HoldOff(); err != nil {
			return err
		}
	}
	err := p.takeLoginLocked(ctx)
	if p.gate != nil {
		err = p.gate.Note(err)
	}
	return err
}

func (p *Parser) takeLoginLocked(ctx context.Context) error {
	host := strings.TrimRight(strings.TrimSpace(p.config().Bitru.Host), "/")
	login := p.config().Bitru.Login
	if host == "" || strings.TrimSpace(login.U) == "" || strings.TrimSpace(login.P) == "" {
		return fmt.Errorf("bitru: login is not configured: %w", core.ErrNotAuthorized)
	}
	loginURL := host + "/takelogin.php"
	tracker := p.config().Bitru
	cookie := strings.TrimSpace(tracker.Cookie)
	if fc, _ := p.Fetcher.GetFlareCookiesContext(ctx, loginURL); fc != "" {
		cookie = core.MergeCookieStrings(cookie, fc)
	}
	tracker.Cookie = cookie
	form := url.Values{
		"login":    {login.U},
		"password": {login.P},
		"remember": {"1"},
	}
	res, err := p.Fetcher.Do(loginURL, tracker, core.FetchOptions{
		Context:     ctx,
		Method:      http.MethodPost,
		Body:        []byte(form.Encode()),
		ContentType: "application/x-www-form-urlencoded",
		NoRedirect:  true,
		ExtraHeaders: map[string]string{
			"Referer": host + "/",
			"Origin":  host,
		},
	})
	if err != nil {
		return fmt.Errorf("bitru: login: %w", err)
	}
	fresh := setCookiesFromHeaders(res.Header)
	if !hasBitruAuth(fresh) {
		return fmt.Errorf("bitru: login rejected (status %d, cookies [%s]): %w", res.StatusCode, core.CookieNames(fresh), core.ErrNotAuthorized)
	}
	merged := core.MergeCookieStrings(cookie, fresh)
	p.cookieMu.Lock()
	p.cookie = merged
	p.cookieT = time.Now()
	p.cookieMu.Unlock()
	if err := core.DefaultSessionStore().SaveAuth(p.domain, merged); err != nil {
		log.Printf("bitru: save session cookie: %v", err)
	}
	log.Printf("bitru: login OK, cookies=[%s]", core.CookieNames(merged))
	return nil
}

// rateWait keeps download.php under bitru's own "Чуть помедленнее!" limit.
func (p *Parser) rateWait() {
	p.rateMu.Lock()
	defer p.rateMu.Unlock()
	since := time.Since(p.lastRequest)
	if since < bitruRequestGap {
		time.Sleep(bitruRequestGap - since)
	}
	p.lastRequest = time.Now()
}

func isBitruSlowPage(data []byte) bool {
	return bytes.Contains(data, []byte("Чуть помедленнее"))
}

func (p *Parser) fetchBrowse(ctx context.Context, cat string, page int) (string, error) {
	if p.Fetcher == nil {
		return "", fmt.Errorf("bitru: Fetcher not initialized")
	}
	if err := p.ensureLogin(ctx); err != nil {
		return "", err
	}
	if page <= 0 {
		page = 1
	}
	urlv := strings.TrimRight(p.config().Bitru.Host, "/") + "/browse.php?tmp=" + cat + "&page=" + strconv.Itoa(page)
	for attempt := 0; attempt < 2; attempt++ {
		p.rateWait()
		body, status, err := p.Fetcher.GetStringContext(ctx, urlv, p.settings())
		if err != nil {
			return "", err
		}
		if status >= 200 && status < 300 && strings.Contains(body, `id="logo"`) {
			return body, nil
		}
		// 503 from Fetcher means flaresolverr couldn't give us anything
		// (circuit breaker / service shutdown). Cookies aren't the problem —
		// invalidating them and retrying would hit the same cooldown.
		if status == 503 {
			log.Printf("bitru: flaresolverr unavailable status=503 url=%s", urlv)
			return "", fmt.Errorf("bitru flaresolverr unavailable: %w", core.ErrFlareCooldown)
		}
		// 429 is bitru's own rate limit, not Cloudflare and not our cookies.
		// This parser already treats it as a quota on api.php?download=
		// (errRateLimited, waited out rather than retried blind); browse.php
		// answers it too, with a 17-byte body. Invalidating the session on it
		// throws away a working clearance and buys a cold solve — 8 s in the
		// browser plus the launch, which is the shape that stalls it — for a
		// condition the cookie had nothing to do with. Measured on the
		// production box 2026-11-13: one such invalidation, immediately
		// followed by `session invalidated for bitru.org` and a cold solve.
		if status == 429 {
			log.Printf("bitru: rate limited status=429 bodyLen=%d url=%s — keeping the session", len(body), urlv)
			return "", fmt.Errorf("bitru rate limited (429)")
		}
		// A Cloudflare interstitial is not ours to act on, and acting on it
		// here is expensive. Fetcher already owns that decision and has more
		// to decide it with: it knows how old the clearance is, so a challenge
		// on one minted seconds ago means the cookie is fine and the page has
		// to come from the browser (markReplayHostile), while a challenge on
		// an old one means it really is stale and gets dropped. Invalidating
		// from here overrides that with the one answer that is always
		// expensive — a cold solve, ~9 s in the browser plus the launch, per
		// page.
		//
		// Measured on the production box 2026-11-14 22:00 → 2026-11-15 20:00:
		// bitru answered 403 with a challenge body on every page for 22 hours
		// (the library could not see a Russian-language interstitial, fixed
		// upstream), and this branch turned that into **~180 cold solves an
		// hour** — 2 641 of them — every one reporting clearance=true and
		// every page still 403. One retry is still worth taking, because the
		// challenge is stochastic; a second browser render costs ~3 s.
		if attempt == 0 {
			if core.LooksLikeCFChallenge([]byte(body)) {
				log.Printf("bitru: cloudflare interstitial status=%d bodyLen=%d url=%s — keeping the session, retrying through the browser", status, len(body), urlv)
				continue
			}
			log.Printf("bitru: invalid response status=%d hasMarker=%v bodyLen=%d url=%s — invalidating session, retry", status, strings.Contains(body, `id="logo"`), len(body), urlv)
			p.Fetcher.InvalidateSession(urlv)
			continue
		}
		log.Printf("bitru: retry failed status=%d bodyLen=%d url=%s", status, len(body), urlv)
		return "", fmt.Errorf("bitru status %d", status)
	}
	return "", nil
}

func bitruQuotaResetAt(now time.Time) time.Time {
	y, m, d := now.Date()
	return time.Date(y, m, d+1, 0, 0, 0, 0, now.Location())
}

func isBitruDailyLimitPage(data []byte) bool {
	return bytes.Contains(data, []byte("Достигнут суточный лимит скачиваний"))
}

func (p *Parser) reserveDownload(ctx context.Context, owner string) error {
	if p.DB == nil {
		return nil
	}
	now := time.Now()
	res, err := p.DB.ReserveQuota(ctx, trackerName, owner, storage.QuotaDay(now), now)
	if err != nil {
		return fmt.Errorf("bitru: reserve quota: %w", err)
	}
	if res.Allowed {
		return nil
	}
	p.rateLimited.Store(true)
	until := res.State.BlockedUntil
	if !until.After(now) {
		until = bitruQuotaResetAt(now)
	}
	return &core.RateLimitedError{Tracker: trackerName, Reason: res.Reason, Until: until}
}

func (p *Parser) refundDownload(ctx context.Context, owner string) {
	if p.DB == nil {
		return
	}
	if err := p.DB.RefundQuota(ctx, trackerName, owner, storage.QuotaDay(time.Now())); err != nil {
		log.Printf("bitru: refund quota: %v", err)
	}
}

func (p *Parser) handleDailyLimit(ctx context.Context, owner string) error {
	p.refundDownload(ctx, owner)
	now := time.Now()
	if p.DB != nil {
		if st, err := p.DB.LoadQuota(ctx, trackerName); err == nil && st.Used > 0 {
			if err := p.DB.RecordQuotaLimit(ctx, trackerName, st.Used, false); err != nil {
				log.Printf("bitru: record quota limit: %v", err)
			}
		}
		until := bitruQuotaResetAt(now)
		if err := p.DB.BlockQuota(ctx, trackerName, until, "bitru daily download limit"); err != nil {
			log.Printf("bitru: block quota: %v", err)
		}
	}
	p.rateLimited.Store(true)
	return &core.RateLimitedError{Tracker: trackerName, Reason: "bitru daily download limit", Until: bitruQuotaResetAt(now)}
}

func (p *Parser) download(ctx context.Context, rawURL, referer string) ([]byte, error) {
	return p.downloadAs(ctx, rawURL, referer, storage.QuotaOwnerSweep)
}

func (p *Parser) downloadAs(ctx context.Context, rawURL, referer, owner string) ([]byte, error) {
	if p.Fetcher == nil {
		return nil, fmt.Errorf("bitru: Fetcher not initialized")
	}
	if err := p.reserveDownload(ctx, owner); err != nil {
		return nil, err
	}
	tracker := p.settings()
	for attempt := 0; attempt < bitruDownloadAttempts; attempt++ {
		p.rateWait()
		res, err := p.Fetcher.Do(rawURL, tracker, core.FetchOptions{
			Context:      ctx,
			Method:       http.MethodGet,
			ExtraHeaders: map[string]string{"Referer": referer},
		})
		if err != nil {
			p.refundDownload(ctx, owner)
			return nil, err
		}
		if isBitruDailyLimitPage(res.Body) {
			return nil, p.handleDailyLimit(ctx, owner)
		}
		if res.StatusCode == http.StatusTooManyRequests || isBitruSlowPage(res.Body) {
			if attempt+1 < bitruDownloadAttempts {
				wait := bitruRateLimitRetry * time.Duration(attempt+1)
				log.Printf("bitru: download throttled status=%d url=%s — retrying in %s", res.StatusCode, rawURL, wait)
				select {
				case <-ctx.Done():
					p.refundDownload(ctx, owner)
					return nil, ctx.Err()
				case <-time.After(wait):
				}
				continue
			}
			p.refundDownload(ctx, owner)
			return nil, fmt.Errorf("download %s: %w", rawURL, errBitruRateLimited)
		}
		if res.StatusCode < 200 || res.StatusCode >= 300 {
			p.refundDownload(ctx, owner)
			return nil, fmt.Errorf("download status %d", res.StatusCode)
		}
		if len(res.Body) == 0 || res.Body[0] != 'd' {
			p.refundDownload(ctx, owner)
			return nil, fmt.Errorf("download %s: expected .torrent, got %d bytes", rawURL, len(res.Body))
		}
		return res.Body, nil
	}
	p.refundDownload(ctx, owner)
	return nil, fmt.Errorf("download %s: %w", rawURL, errBitruRateLimited)
}

// QuickSearch отвечает на запрос LAMPA из поиска Bitru; скачивания списываются
// из 20% резерва, который фоновый обход не трогает.
func (p *Parser) QuickSearch(ctx context.Context, query string) (int, error) {
	return p.QuickSearchHinted(ctx, query, search.LiveSearchHint{})
}

// QuickSearchHinted is QuickSearch with the client's card filters.
func (p *Parser) QuickSearchHinted(ctx context.Context, query string, hint search.LiveSearchHint) (int, error) {
	if isDisabled(p.config().DisableTrackers, trackerName) {
		return 0, nil
	}
	host := strings.TrimRight(strings.TrimSpace(p.config().Bitru.Host), "/")
	if host == "" {
		return 0, fmt.Errorf("bitru: host is not configured")
	}
	if err := p.ensureLogin(ctx); err != nil {
		return 0, err
	}
	p.rateLimited.Store(false)
	rawURL := host + "/browse.php?s=" + url.QueryEscape(strings.TrimSpace(query))
	data, status, err := p.Fetcher.GetStringContext(ctx, rawURL, p.settings())
	if err != nil {
		return 0, err
	}
	if status < 200 || status >= 300 {
		return 0, fmt.Errorf("bitru: search answered HTTP %d", status)
	}
	htmlBody := string(data)
	if !strings.Contains(htmlBody, `id="logo"`) {
		return 0, nil
	}
	items := parseSearchHTML(host, htmlBody, time.Now().UTC())
	if len(items) == 0 {
		log.Printf("bitru: quicksearch query=%q parsed 0 rows", query)
		return 0, nil
	}
	rawRows := len(items)
	items = search.SelectLiveCandidates(items, bitruLiveSearchRows, query, hint)
	if len(items) == 0 {
		log.Printf("bitru: quicksearch query=%q parsed %d rows, 0 relevant", query, rawRows)
		return 0, nil
	}
	added, updated, skipped, failed, err := p.saveTorrentsWithOwner(ctx, items, storage.QuotaOwnerLive)
	if added+updated == 0 {
		log.Printf("bitru: quicksearch query=%q rows=%d added=%d updated=%d skipped=%d failed=%d err=%v", query, len(items), added, updated, skipped, failed, err)
		if err == nil && p.rateLimited.Load() {
			return 0, &core.RateLimitedError{Tracker: trackerName, Reason: "bitru daily download quota is spent", Until: bitruQuotaResetAt(time.Now())}
		}
	}
	return added + updated, err
}

func (p *Parser) loadTasks() error {
	tasks, err := common.LoadTasks[map[string][]Task](p.DataDir, "bitru")
	if err != nil {
		return err
	}
	p.tasks = common.EnsureTaskMap(tasks)
	return nil
}

func (p *Parser) saveTasksLocked() error {
	p.tasks = common.EnsureTaskMap(p.tasks)
	return common.SaveTasks(p.DataDir, "bitru", p.tasks)
}

func cloneTasks(src map[string][]Task) map[string][]Task {
	return common.CloneTaskMap(src)
}

func fileTime(t storage.TorrentDetails) time.Time {
	for _, key := range []string{"updateTime", "createTime"} {
		if tm, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(asString(t[key]))); err == nil {
			return tm.UTC()
		}
	}
	return time.Time{}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
func asString(v any) string { return convert.String(v) }
func isDisabled(list []string, tracker string) bool {
	for _, v := range list {
		if strings.EqualFold(strings.TrimSpace(v), tracker) {
			return true
		}
	}
	return false
}

func (p *Parser) config() *app.Config {
	if c := p.liveConfig.Load(); c != nil {
		return c
	}
	return &p.Config
}

func (p *Parser) UpdateConfig(cfg app.Config) {
	old := p.config().Bitru
	c := cfg
	p.liveConfig.Store(&c)
	if p.Fetcher != nil {
		p.Fetcher.UpdateConfig(cfg)
	}
	if old.Host != cfg.Bitru.Host || old.Login != cfg.Bitru.Login || old.Cookie != cfg.Bitru.Cookie {
		p.cookieMu.Lock()
		p.cookie = ""
		p.cookieT = time.Time{}
		p.cookieMu.Unlock()
		p.domain = core.DomainFromHost(cfg.Bitru.Host)
		_ = core.DefaultSessionStore().DeleteAuth(p.domain)
	}
}
