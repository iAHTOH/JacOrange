package kinozal

import (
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
	"unicode/utf8"

	"jacorange/app"
	"jacorange/core"
	"jacorange/cron/common"
	"jacorange/internal/convert"
	"jacorange/search"
	"jacorange/storage"
)

const trackerName = "kinozal"

var parseCats = []string{"45", "46", "8", "6", "15", "17", "35", "39", "13", "14", "24", "11", "9", "47", "18", "37", "12", "10", "7", "16", "49", "50", "21", "22", "20"}

var (
	browsePagesRe = regexp.MustCompile(`page=([0-9]+)[^"]*"[^>]*>[0-9]+</a></li><li><a rel="next"`)
	rowSplitRe    = regexp.MustCompile(`<tr class=('first bg'|bg)>`)
	cleanSpaceRe  = regexp.MustCompile(`[\n\r\t\x{00A0} ]+`)
	dateOnlyRe    = regexp.MustCompile(`<td class='s'>([0-9]{2}\.[0-9]{2}\.[0-9]{4}) в [0-9]{2}:[0-9]{2}</td>`)
	movieMainRe   = regexp.MustCompile(`^([^\(/]+) (\([^\)/]+\) )?/ ([^\(/]+) (\([^\)/]+\) )?/ ([0-9]{4})`)
	movieShortRe  = regexp.MustCompile(`^([^/\(]+) / ([0-9]{4})`)
	rusSeasonRe   = regexp.MustCompile(`^([^\(/]+) (\([^\)/]+\) )?\([0-9\-]+ сезоны?: [^\)/]+\) ([^/]+ )?/ ([0-9]{4})`)
	rusSeriesRe   = regexp.MustCompile(`^([^\(/]+) (\([^\)/]+\) )?\([^\)/]+\) ([^/]+ )?/ ([0-9]{4})`)
	mp1Re         = regexp.MustCompile(`(?is)href="/(details.php\?id=[0-9]+)"`)
	mp2Re         = regexp.MustCompile(`(?is)class="r[0-9]+">([^<]+)</a>`)
	mp3Re         = regexp.MustCompile(`(?is)<td class='sl_s'>([0-9]+)</td>`)
	mp4Re         = regexp.MustCompile(`(?is)<td class='sl_p'>([0-9]+)</td>`)
	// КБ and ТБ are included because a row whose size falls outside the listed
	// units fails the "all fields present" guard in parsePage and is dropped
	// entirely. Multi-season packs do reach terabytes; storage/fulldetails.go
	// and every sibling parser already understand ТБ.
	mp5Re       = regexp.MustCompile(`(?is)<td class='s'>([0-9\.,]+ (КБ|МБ|ГБ|ТБ))</td>`)
	forSeasonRe = regexp.MustCompile(`^([^\(/]+) (\([^\)/]+\) )?\([0-9\-]+ сезоны?: [^\)/]+\) ([^/]+ )?/ ([^\(/]+) / ([0-9]{4})`)
	forSeriesRe = regexp.MustCompile(`^([^\(/]+) (\([^\)/]+\) )?\([^\)/]+\) ([^/]+ )?/ ([^\(/]+) / ([0-9]{4})`)
	forShortRe  = regexp.MustCompile(`^([^\(/]+) / ([^\(/]+) / ([0-9]{4})`)
	tvMainRe    = regexp.MustCompile(`^([^\(/]+) (\([^\)/]+\) )?/ ([^\(/]+) / ([0-9]{4})`)
	tvShortRe   = regexp.MustCompile(`^([^/\(]+) (\([^\)/]+\) )?/ ([0-9]{4})`)
	idURLRe     = regexp.MustCompile(`\?id=([0-9]+)`)
	// Sanity check that a browse response is a real tracker page rather than
	// an error or a redirect body. Matched on the brand root only: the site
	// rebranded "Кинозал.ТВ" -> "Кинозал.GURU" with the 2026 domain move, and
	// pinning the full old name made every page fail this guard — parsePage
	// then returned zero records with no error, which read as "no new
	// torrents" instead of "parser is broken".
	kinozalTitleRe = regexp.MustCompile(`Кинозал\.[^<]*</title>`)
	hashRe         = regexp.MustCompile(`<ul><li>Инфо хеш: +([^<]+)</li>`)

	inlineReC4d16cRe = regexp.MustCompile(`uid=([0-9]+)`)
	inlineReF31405Re = regexp.MustCompile(`pass=([^;]+)(;|$)`)

	fallbackSplitRe = regexp.MustCompile(`(\[|/|\(|\|)`)
	dateLeadingZero = regexp.MustCompile(`^[0-9]\.`)
	// serialWordsRe spots the season marker that tells a search hit apart from
	// a film when the search page carries no category.
	serialWordsRe = regexp.MustCompile(`(?i)(сезон|\[S\d{1,2}|\bS\d{1,2}E\d{1,2}\b|/ +[0-9]{1,2} +сезон)`)
)

// monthSubsts is the precompiled set of month-name normalizers used by
// parseCreateTime. Replacing 36+ MustCompile calls per invocation with a
// single shared slice cuts the per-row regex cost on kinozal listings.
type monthSubst struct {
	re *regexp.Regexp
	to string
}

var monthSubsts = func() []monthSubst {
	raw := []struct{ pat, to string }{
		{` янв\.? `, `.01.`}, {` февр?\.? `, `.02.`}, {` март?\.? `, `.03.`}, {` апр\.? `, `.04.`},
		{` май `, `.05.`}, {` июнь?\.? `, `.06.`}, {` июль?\.? `, `.07.`}, {` авг\.? `, `.08.`},
		{` сент?\.? `, `.09.`}, {` окт\.? `, `.10.`}, {` нояб?\.? `, `.11.`}, {` дек\.? `, `.12.`},
		{` январ(ь|я)?\.? `, `.01.`}, {` феврал(ь|я)?\.? `, `.02.`}, {` марта?\.? `, `.03.`}, {` апрел(ь|я)?\.? `, `.04.`},
		{` май?я?\.? `, `.05.`}, {` июн(ь|я)?\.? `, `.06.`}, {` июл(ь|я)?\.? `, `.07.`}, {` августа?\.? `, `.08.`},
		{` сентябр(ь|я)?\.? `, `.09.`}, {` октябр(ь|я)?\.? `, `.10.`}, {` ноябр(ь|я)?\.? `, `.11.`}, {` декабр(ь|я)?\.? `, `.12.`},
		{` jan `, `.01.`}, {` feb `, `.02.`}, {` mar `, `.03.`}, {` apr `, `.04.`}, {` may `, `.05.`}, {` jun `, `.06.`},
		{` jul `, `.07.`}, {` aug `, `.08.`}, {` sep `, `.09.`}, {` oct `, `.10.`}, {` nov `, `.11.`}, {` dec `, `.12.`},
	}
	out := make([]monthSubst, len(raw))
	for i, r := range raw {
		out[i] = monthSubst{re: regexp.MustCompile(r.pat), to: r.to}
	}
	return out
}()

type Task struct {
	UpdateTime string `json:"updateTime"`
	Page       int    `json:"page"`
	// Cycle bookkeeping; embedded so the stored map stays flat.
	core.CycleFields
}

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
	loc        *time.Location

	mu sync.Mutex
	// One flag for Parse and ParseAllTask, not one each. With a guard apiece
	// both swept at once — parsealltask is scheduled every few minutes while a
	// full sweep runs for hours — so two runs drove the same session, the same
	// login path and the same rate limit at the tracker.
	busy             bool
	latestMu         sync.Mutex
	tasks            map[string]map[string][]Task
	cookieMu         sync.Mutex
	cookie           string
	lastLoginAttempt time.Time
	loginBlockUntil  time.Time
	loginBlockReason string

	// quotaUntil is when to try get_srv_details.php again after the account's
	// daily view limit answered. Once it is spent every further lookup in the
	// run is answered the same way, so continuing to send them is ~800 pointless
	// requests at the tracker (measured 2026-11-13: fetched=1250 failed=842).
	//
	// A window rather than a per-run flag, because the cap is daily: it expires
	// on its own, it survives into the next run without any reset plumbing, and
	// it costs one probe per window to notice the day has rolled over. Same
	// shape as bitru's quota handling, which stops downloading and leaves the
	// rest for the next pass.
	//
	// The gate is shared by every path that reads a details page — a sweep and
	// an on-demand search from a client both check it before sending anything,
	// so neither can spend a view the other was waiting for.
	quota core.RateGate
	// rateLimited remembers that the current run was stopped by the daily
	// quota ledger (including the 80% sweep budget), even when the site
	// itself never answered with its limit page.
	rateLimited atomic.Bool
}

// domainKey is the session-store key for the configured host. It is derived on
// every call rather than cached at construction: a live config reload replaces
// Config in place (server.UpdateConfig) without rebuilding the parser, so a
// cached value would keep pointing at the previous domain after a host change
// and the auth cookie would be written to the wrong Data/cookie/<domain>.json.
func (p *Parser) domainKey() string {
	return core.DomainFromHost(requestHost(p.config().Kinozal))
}

func New(cfg app.Config, db storage.Store, dataDir string) *Parser {
	loc, _ := time.LoadLocation("Asia/Jerusalem")
	if loc == nil {
		loc = time.Local
	}
	p := &Parser{Config: cfg, DB: db, DataDir: dataDir, Fetcher: core.NewFetcher(cfg), loc: loc, tasks: map[string]map[string][]Task{}}
	_ = p.loadTasks()
	p.loadQuota()
	if saved, _ := core.DefaultSessionStore().LoadAuth(p.domainKey()); saved != "" {
		p.cookie = saved
		log.Printf("kinozal: loaded saved cookie from disk")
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
	// Login before parsing — resolveMagnet requires auth
	if err := p.requireLogin(ctx); err != nil {
		return ParseResult{Status: core.StatusWorkLogin}, err
	}
	if err := p.authorize(ctx); err != nil {
		return ParseResult{Status: core.StatusWorkLogin}, err
	}
	res := ParseResult{Status: "ok", PerCategory: map[string]int{}}
	{
		log.Printf("kinozal: starting parse, cookie=[%s]", core.CookieNames(p.getCookie()))
	}
	for _, cat := range parseCats {
		items, err := p.parsePage(ctx, cat, page, "")
		if err != nil {
			return res, err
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
		log.Printf("kinozal: cat=%s fetched=%d added=%d skipped=%d failed=%d", cat, len(items), a, s, f)
	}
	// A run that lost its magnets to the account's daily cap is not a quiet
	// day and not a parser fault either, so it says so rather than reporting a
	// bare `ok` with a large `failed` — which on /trackers is indistinguishable
	// from rows that are genuinely broken. Same treatment subsplease gives its
	// throttling: a named status, not an error, because the listings did parse.
	if p.viewLimitInForce() {
		res.Status = "rate_limited"
	}
	log.Printf("kinozal: done fetched=%d added=%d skipped=%d failed=%d status=%s", res.Fetched, res.Added, res.Skipped, res.Failed, res.Status)
	return res, nil
}

func (p *Parser) UpdateTasksParse(ctx context.Context) (map[string]map[string][]Task, error) {
	if err := p.requireLogin(ctx); err != nil {
		return nil, err
	}
	if err := p.authorize(ctx); err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.tasks == nil {
		p.tasks = map[string]map[string][]Task{}
	}
	for _, cat := range parseCats {
		for year := time.Now().In(p.loc).Year(); year >= 1990; year-- {
			arg := fmt.Sprintf("&d=%d&t=1", year)
			htmlBody, err := p.fetchBrowse(ctx, cat, 0, arg)
			if err != nil || htmlBody == "" {
				continue
			}
			maxPages := 0
			if m := browsePagesRe.FindStringSubmatch(htmlBody); len(m) > 1 {
				maxPages, _ = strconv.Atoi(strings.TrimSpace(m[1]))
			}
			if _, ok := p.tasks[cat]; !ok {
				p.tasks[cat] = map[string][]Task{}
			}
			// Keep every existing slot here and prune once, below, through the
			// guarded helper. Filtering by `t.Page <= maxPages` at this point
			// looks equivalent but is not: browsePagesRe fails to match on any
			// body that is not a listing — a Cloudflare page, the login wall,
			// a changed layout — maxPages stays 0, and the whole sweep plan for
			// the category is dropped to page 0 without a word.
			pagesMap := map[int]Task{}
			for _, t := range p.tasks[cat][arg] {
				pagesMap[t.Page] = t
			}
			for page := 0; page <= maxPages; page++ {
				if _, ok := pagesMap[page]; !ok {
					pagesMap[page] = Task{Page: page, UpdateTime: "0001-01-01T00:00:00"}
				}
			}
			merged := make([]Task, 0, len(pagesMap))
			for _, t := range pagesMap {
				merged = append(merged, t)
			}
			sort.Slice(merged, func(i, j int) bool { return merged[i].Page < merged[j].Page })
			merged, pruned := core.PruneTaskPages(merged, func(t Task) int { return t.Page }, maxPages)
			if pruned > 0 {
				log.Printf("kinozal: updatetasksparse cat=%s arg=%q maxPage=%d pruned=%d remaining=%d", cat, arg, maxPages, pruned, len(merged))
			}
			p.tasks[cat][arg] = merged
		}
	}
	if err := p.saveTasksLocked(); err != nil {
		return nil, err
	}
	return cloneTasks(p.tasks), nil
}

// sweptByParseAllTask reports whether a browse argument belongs to the full
// sweep's plan.
//
// kinozal's map is nested: category, then the browse argument, then pages. The
// per-year arguments (`&d=<year>&t=1`) are what UpdateTasksParse builds and
// what ParseAllTask walks. The **empty** argument is ParseLatest's own bucket —
// markLatestPageToday stamps the plain unfiltered listing there, 100 pages per
// category — and ParseAllTask has always skipped it, because those pages
// belong to the partial task.
//
// This is one predicate rather than a condition repeated per loop because the
// cycle has to count exactly what the sweep visits. It did not: the cycle
// builder took every argument, so 2500 of kinozal's 8901 slots (25 categories
// x 100 latest pages) were counted and never visited, pending could not reach
// zero, and the cycle opened on 2026-09-26 never rotated. Measured on
// production 2026-11-27 — 74 runs in one day, every one of them
// `pending=2500->2500/8901 … processed=0/6401`, i.e. a full sweep that had done
// nothing for two months while reporting ok.
func sweptByParseAllTask(arg string) bool { return arg != "" }

// beginCycleLocked opens (or rotates) the sweep cycle. Caller holds p.mu.
func (p *Parser) beginCycleLocked() (*core.ParseAllCycle, int, int) {
	slots, keys := core.CycleSlotsFromNestedMap[Task](p.tasks, func(t Task) int { return t.Page }, sweptByParseAllTask)
	cycle, pending := core.BeginParseAllCycle(
		core.ParseAllCyclePath(p.DataDir, trackerName),
		core.MapFingerprint(keys),
		slots,
		func(i int) bool { return slots[i].(*Task).UpdatedToday(p.loc) },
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
func (p *Parser) settle(cycle *core.ParseAllCycle, cat, arg string, page int, ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if argMap, found := p.tasks[cat]; found {
		if list, found := argMap[arg]; found {
			for i := range list {
				if list[i].Page == page {
					if core.NoteParseAllAttempt(trackerName, &list[i], cycle, ok) && ok {
						list[i].MarkToday(p.loc)
					}
				}
			}
			argMap[arg] = list
			p.tasks[cat] = argMap
		}
	}
	_ = p.saveTasksLocked()
}

func (p *Parser) ParseAllTask(ctx context.Context, force bool) (string, error) {
	if err := p.requireLogin(ctx); err != nil {
		return "", err
	}
	if err := p.authorize(ctx); err != nil {
		return "", err
	}
	p.rateLimited.Store(false)
	p.mu.Lock()
	if p.busy {
		p.mu.Unlock()
		return "work", nil
	}
	p.busy = true
	snapshot := cloneTasks(p.tasks)
	p.mu.Unlock()
	defer func() { p.mu.Lock(); p.busy = false; p.mu.Unlock() }()

	if len(snapshot) == 0 {
		log.Printf("kinozal: parsealltask — tasks empty, running updatetasksparse first")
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
	for _, byArg := range snapshot {
		for arg, list := range byArg {
			if !sweptByParseAllTask(arg) {
				continue
			}
			totalPages += len(list)
		}
	}
	processed, fetched, added, updated, skipped, failed, errs := 0, 0, 0, 0, 0, 0, 0
	for cat, byArg := range snapshot {
		for arg, list := range byArg {
			if !sweptByParseAllTask(arg) {
				continue
			}
			for _, task := range list {
				if !force && !core.PendingInCycle(&task, cycle) {
					continue
				}
				if p.config().Kinozal.ParseDelay > 0 {
					select {
					case <-ctx.Done():
						return "", ctx.Err()
					case <-time.After(time.Duration(p.config().Kinozal.ParseDelay) * time.Millisecond):
					}
				}
				items, err := p.parsePage(ctx, cat, task.Page, arg)
				if err != nil {
					// Not this page's fault, and every page left in the map
					// will fail the same way: after ParseAllFailBudget
					// attempts a page settles as swept having never been read.
					if errors.Is(err, core.ErrNotAuthorized) {
						log.Printf("kinozal: parsealltask stopped at cat=%s arg=%s page=%d after %d pages: %v", cat, arg, task.Page, processed, err)
						return "", err
					}
					log.Printf("kinozal: parsealltask cat=%s arg=%s page=%d error: %v", cat, arg, task.Page, err)
					p.settle(cycle, cat, arg, task.Page, false)
					errs++
					continue
				}
				processed++
				if len(items) == 0 {
					log.Printf("kinozal: parsealltask cat=%s arg=%s page=%d empty (marking today)", cat, arg, task.Page)
					p.settle(cycle, cat, arg, task.Page, true)
					continue
				}
				a, u, s, f, err := p.saveTorrents(ctx, items)
				if err != nil {
					log.Printf("kinozal: parsealltask cat=%s arg=%s page=%d save error: %v", cat, arg, task.Page, err)
					errs++
					continue
				}
				fetched += len(items)
				added += a
				updated += u
				skipped += s
				failed += f
				log.Printf("kinozal: parsealltask cat=%s arg=%s page=%d fetched=%d added=%d skipped=%d failed=%d", cat, arg, task.Page, len(items), a, s, f)
				p.settle(cycle, cat, arg, task.Page, true)
			}
		}
	}
	p.mu.Lock()
	cycleSlots, _ := core.CycleSlotsFromNestedMap[Task](p.tasks, func(t Task) int { return t.Page }, sweptByParseAllTask)
	pendingLeft := core.CountPendingInCycle(cycleSlots, cycle)
	p.mu.Unlock()
	log.Printf("kinozal: parsealltask cycle=%s pending=%d->%d/%d", cycle.CycleID, pendingAtStart, pendingLeft, cycleTotal)
	log.Printf("kinozal: parsealltask done processed=%d/%d fetched=%d added=%d updated=%d skipped=%d failed=%d errors=%d", processed, totalPages, fetched, added, updated, skipped, failed, errs)
	return "ok", nil
}

func (p *Parser) ParseLatest(ctx context.Context, pages int) (string, error) {
	if !p.latestMu.TryLock() {
		return "work", nil
	}
	defer p.latestMu.Unlock()
	if err := p.requireLogin(ctx); err != nil {
		return "", err
	}
	if err := p.authorize(ctx); err != nil {
		return "", err
	}
	p.rateLimited.Store(false)
	if pages <= 0 {
		pages = 100
	}
	if pages > 100 {
		pages = 100
	}
	var lines []string
	processed, fetched, added, updated, skipped, failed, errs := 0, 0, 0, 0, 0, 0, 0
	for _, cat := range parseCats {
		for page := 0; page < pages; page++ {
			if p.config().Kinozal.ParseDelay > 0 {
				select {
				case <-ctx.Done():
					return "", ctx.Err()
				case <-time.After(time.Duration(p.config().Kinozal.ParseDelay) * time.Millisecond):
				}
			}
			items, err := p.parsePage(ctx, cat, page, "")
			if err != nil {
				log.Printf("kinozal: parselatest cat=%s page=%d error: %v", cat, page, err)
				errs++
				continue
			}
			processed++
			if len(items) == 0 {
				log.Printf("kinozal: parselatest cat=%s page=%d empty (marking today)", cat, page)
				p.markLatestPageToday(cat, page)
				continue
			}
			a, u, s, f, err := p.saveTorrents(ctx, items)
			if err != nil {
				log.Printf("kinozal: parselatest cat=%s page=%d save error: %v", cat, page, err)
				errs++
				continue
			}
			fetched += len(items)
			added += a
			updated += u
			skipped += s
			failed += f
			log.Printf("kinozal: parselatest cat=%s page=%d fetched=%d added=%d skipped=%d failed=%d", cat, page, len(items), a, s, f)
			p.markLatestPageToday(cat, page)
			lines = append(lines, fmt.Sprintf("%s - %d", cat, page))
		}
	}
	log.Printf("kinozal: parselatest done processed=%d fetched=%d added=%d updated=%d skipped=%d failed=%d errors=%d", processed, fetched, added, updated, skipped, failed, errs)
	if len(lines) == 0 {
		return "ok", nil
	}
	return strings.Join(lines, "\n") + "\n", nil
}

func (p *Parser) markLatestPageToday(cat string, page int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.tasks == nil {
		p.tasks = map[string]map[string][]Task{}
	}
	if _, ok := p.tasks[cat]; !ok {
		p.tasks[cat] = map[string][]Task{}
	}
	list := p.tasks[cat][""]
	found := false
	for i := range list {
		if list[i].Page == page {
			list[i].MarkToday(p.loc)
			found = true
			break
		}
	}
	if !found {
		t := Task{Page: page}
		t.MarkToday(p.loc)
		list = append(list, t)
	}
	p.tasks[cat][""] = list
	_ = p.saveTasksLocked()
}

func (p *Parser) parsePage(ctx context.Context, cat string, page int, arg string) ([]storage.TorrentDetails, error) {
	htmlBody, err := p.fetchBrowse(ctx, cat, page, arg)
	if err != nil {
		return nil, err
	}
	// A body that is not a kinozal listing is most often the login page: a
	// guest is 302'd to login.php?m=5 and the Fetcher follows, so the brand
	// title is missing. The re-login below used to sit *after* this return,
	// which made it unreachable for exactly the case it was written for — a
	// session dying mid-run — so the sweep then failed every remaining
	// category and spent each page's cycle budget on it.
	if htmlBody == "" || !kinozalTitleRe.MatchString(htmlBody) {
		log.Printf("kinozal: c=%s page=%d is not a kinozal listing (%d bytes) — re-authenticating", cat, page, len(htmlBody))
		if err := p.relogin(ctx); err != nil {
			return nil, err
		}
		htmlBody, err = p.fetchBrowse(ctx, cat, page, arg)
		if err != nil {
			return nil, err
		}
		if htmlBody == "" || !kinozalTitleRe.MatchString(htmlBody) {
			// Not (nil, nil): silence here is what made a rebrand
			// ("Кинозал.ТВ" -> "Кинозал.GURU") read as 25 quiet categories
			// for weeks. Wrapping the sentinel stops the sweep instead of
			// letting it walk the map losing a page at a time.
			return nil, fmt.Errorf("kinozal: c=%s page=%d returned %d bytes that are not a kinozal listing after a fresh login: %w",
				cat, page, len(htmlBody), core.ErrNotAuthorized)
		}
		log.Printf("kinozal: re-login recovered c=%s page=%d", cat, page)
	}
	if p.getCookie() == "" || !strings.Contains(htmlBody, ">Выход</a>") {
		// A listing without the logout marker: loggedIn() treats a real
		// listing as proof of authorization (kinozal bounces guests, so a
		// listing means we are in), so the rows below are parsed either way —
		// but refresh the session so the next page is not borderline.
		if err := p.relogin(ctx); err != nil {
			log.Printf("kinozal: mid-run re-login skipped: %v", err)
		}
	}
	return parseRowsHTML(strings.TrimRight(p.config().Kinozal.Host, "/"), htmlBody, func(string) string { return cat }), nil
}

// parseRowsHTML turns a browse listing into records. Shared by the category
// listing (category from the URL) and QuickSearch, where the search page
// carries no category and it is guessed per row.
func parseRowsHTML(host, htmlBody string, catFor func(title string) string) []storage.TorrentDetails {
	rows := rowSplitRe.Split(replaceBadNames(htmlBody), -1)
	out := make([]storage.TorrentDetails, 0, len(rows))
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, row := range rows[1:] {
		if strings.TrimSpace(row) == "" {
			continue
		}
		reFind := func(re *regexp.Regexp, idx ...int) string {
			group := 1
			if len(idx) > 0 {
				group = idx[0]
			}
			m := re.FindStringSubmatch(row)
			if len(m) <= group {
				return ""
			}
			s := html.UnescapeString(strings.TrimSpace(m[group]))
			s = cleanSpaceRe.ReplaceAllString(s, " ")
			return strings.TrimSpace(s)
		}
		createTime := time.Time{}
		if strings.Contains(row, "<td class='s'>сегодня") {
			createTime = time.Now().UTC()
		} else if strings.Contains(row, "<td class='s'>вчера") {
			createTime = time.Now().UTC().AddDate(0, 0, -1)
		} else if m := dateOnlyRe.FindStringSubmatch(row); len(m) > 1 {
			createTime = parseCreateTime(m[1], "02.01.2006")
		}
		if createTime.IsZero() {
			continue
		}
		urlPath := reFind(mp1Re)
		title := reFind(mp2Re)
		sidRaw := reFind(mp3Re)
		pirRaw := reFind(mp4Re)
		sizeName := reFind(mp5Re)
		if urlPath == "" || title == "" || sidRaw == "" || pirRaw == "" || sizeName == "" {
			continue
		}
		cat := catFor(title)
		name, original, relased := parseTitle(cat, title, row)
		if strings.TrimSpace(name) == "" {
			name = fallbackName(title)
		}
		types := categoryTypes(cat)
		if name == "" || len(types) == 0 {
			continue
		}
		sid, _ := strconv.Atoi(sidRaw)
		pir, _ := strconv.Atoi(pirRaw)
		out = append(out, storage.TorrentRecord{
			TrackerName:  trackerName,
			Types:        types,
			URL:          host + "/" + strings.TrimLeft(urlPath, "/"),
			Title:        title,
			Sid:          sid,
			Pir:          pir,
			SizeName:     sizeName,
			CreateTime:   createTime.UTC().Format(time.RFC3339Nano),
			UpdateTime:   now,
			Name:         name,
			OriginalName: original,
			Relased:      relased,
			SearchName:   core.SearchName(name),
			SearchOrig:   core.SearchName(firstNonEmpty(original, name)),
		}.ToMap())
	}
	return out
}

func (p *Parser) saveTorrents(ctx context.Context, torrents []storage.TorrentDetails) (int, int, int, int, error) {
	return p.saveTorrentsWithOwner(ctx, torrents, storage.QuotaOwnerSweep)
}

func (p *Parser) saveTorrentsWithOwner(ctx context.Context, torrents []storage.TorrentDetails, owner string) (int, int, int, int, error) {
	added, updated, skipped, failed := 0, 0, 0, 0
	plog := core.NewParserLog(trackerName, filepath.Join(p.DB.DataDirPath(), "log"), p.config().LogParsers && p.config().Kinozal.Log)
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
		// Only resolve magnet if title changed or existing has no magnet (C# predicate pattern)
		needMagnet := !exists || asString(existing["title"]) != asString(incoming["title"]) || strings.TrimSpace(asString(existing["magnet"])) == ""
		if needMagnet {
			magnet, err := p.resolveMagnet(ctx, urlv, owner)
			if err != nil {
				plog.WriteFailed(urlv, asString(incoming["title"]))
				failed++
				continue
			}
			if magnet == "" {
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
		if !result.IsNew {
			plog.WriteUpdated(urlv, asString(incoming["title"]))
			updated++
		} else {
			plog.WriteAdded(urlv, asString(incoming["title"]))
			added++
		}
		changed[key] = fileTime(result.Torrent)
	}
	for key, bucket := range bucketCache {
		if _, ok := changed[key]; !ok {
			continue
		}
		if err := p.DB.SaveBucket(key, bucket, changed[key]); err != nil {
			return added, updated, skipped, failed, err
		}
	}
	return added, updated, skipped, failed, nil
}

// viewLimitRe matches kinozal's daily view cap, whatever rank the account
// holds: "Увы, вы Зритель. Вам доступно к просмотру всего 100 раздач в сутки",
// "Опытный Зритель" with 150, and so on. It keys on the cap itself rather than
// on the rank name, which changes as the account moves up.
var (
	viewLimitRe       = regexp.MustCompile(`раздач в сутки`)
	viewLimitNumberRe = regexp.MustCompile(`(?i)([0-9]+)[[:space:]]+раздач[[:space:]]+в[[:space:]]+сутки`)
)

// viewLimitCooldown is how long to stop asking after the daily cap answered.
// Short enough that a run starting after midnight notices within the hour,
// long enough that a multi-hour sweep spends a handful of probes rather than
// hundreds.
const viewLimitCooldown = 30 * time.Minute

// viewLimitReason is what the gate names in its error text and its log line.
const viewLimitReason = "the account's daily view limit"

// viewLimitInForce reports whether the daily cap answered recently enough that
// another details request would be refused the same way.
func (p *Parser) viewLimitInForce() bool {
	return p.quota.InForce() || p.rateLimited.Load()
}

// noteViewLimit opens the cooldown window and persists it in the DB.
func (p *Parser) noteViewLimit() bool {
	until := time.Now().Add(viewLimitCooldown)
	first := p.quota.Block(viewLimitCooldown, viewLimitReason)
	if p.DB != nil {
		if err := p.DB.BlockQuota(context.Background(), trackerName, until, viewLimitReason); err != nil {
			log.Printf("kinozal: save quota block: %v", err)
		}
	}
	return first
}

// viewLimitErr is the wait as an error, or nil while the gate is open.
func (p *Parser) viewLimitErr() error {
	return p.quota.Err(trackerName)
}

// loadQuota restores the persisted cooldown window from the database.
func (p *Parser) loadQuota() {
	if p.DB == nil {
		return
	}
	st, err := p.DB.LoadQuota(context.Background(), trackerName)
	if err != nil {
		log.Printf("kinozal: load quota state: %v", err)
		return
	}
	if st.BlockedUntil.After(time.Now()) {
		p.quota.Restore(st.BlockedUntil, st.BlockedReason)
		log.Printf("kinozal: the daily view limit window is still open from the previous run (until %s)",
			st.BlockedUntil.Local().Format("15:04:05"))
	}
}

func quotaResetAt(now time.Time) time.Time {
	y, m, d := now.Date()
	return time.Date(y, m, d+1, 0, 0, 0, 0, now.Location())
}

func (p *Parser) reserveView(ctx context.Context, owner string) error {
	if err := p.viewLimitErr(); err != nil {
		return err
	}
	now := time.Now()
	if owner == storage.QuotaOwnerSweep && p.rateLimited.Load() {
		return &core.RateLimitedError{
			Tracker: trackerName,
			Reason:  "the background sweep quota budget is spent",
			Until:   quotaResetAt(now),
		}
	}
	if p.DB == nil {
		return nil
	}
	res, err := p.DB.ReserveQuota(ctx, trackerName, owner, storage.QuotaDay(now), now)
	if err != nil {
		return fmt.Errorf("kinozal: reserve quota: %w", err)
	}
	if res.Allowed {
		return nil
	}
	p.rateLimited.Store(true)
	until := res.State.BlockedUntil
	if !until.After(now) {
		until = quotaResetAt(now)
	}
	// The daily limit and a site-imposed block affect both owners, so keep
	// them in the shared gate as well: the next row will not even ask the DB.
	// The 80% sweep budget stays sweep-only and leaves the 20% reserve to live.
	if until.After(now) && (res.State.LearnedLimit > 0 && res.State.Used >= res.State.LearnedLimit || !res.State.BlockedUntil.IsZero()) {
		p.quota.Restore(until, res.Reason)
	}
	return &core.RateLimitedError{Tracker: trackerName, Reason: res.Reason, Until: until}
}

func (p *Parser) refundView(ctx context.Context, owner string) {
	if p.DB == nil {
		return
	}
	if err := p.DB.RefundQuota(ctx, trackerName, owner, storage.QuotaDay(time.Now())); err != nil {
		log.Printf("kinozal: refund quota: %v", err)
	}
}

func (p *Parser) handleViewLimit(ctx context.Context, text string) error {
	if p.DB != nil {
		exact := false
		if m := viewLimitNumberRe.FindStringSubmatch(text); len(m) > 1 {
			if n, _ := strconv.Atoi(m[1]); n > 0 {
				if err := p.DB.RecordQuotaLimit(ctx, trackerName, n, true); err != nil {
					log.Printf("kinozal: record quota limit: %v", err)
				}
				exact = true
			}
		}
		if !exact {
			if st, err := p.DB.LoadQuota(ctx, trackerName); err == nil && st.Used > 0 {
				if err := p.DB.RecordQuotaLimit(ctx, trackerName, st.Used, false); err != nil {
					log.Printf("kinozal: record quota limit: %v", err)
				}
			}
		}
	}
	if p.noteViewLimit() {
		log.Printf("kinozal: the account's daily view limit is spent — %q. No further "+
			"magnet lookups for %s. Listings keep parsing and stored magnets keep being "+
			"reused; only new rows are left without one, and they resolve on a later run. "+
			"This is the account's rank, not a parser fault, and no request shape avoids "+
			"it — GET and POST both get this answer (measured, issue #5).",
			strings.TrimSpace(text), viewLimitCooldown)
	}
	return p.viewLimitErr()
}

func (p *Parser) resolveMagnet(ctx context.Context, detailURL, owner string) (string, error) {
	idm := idURLRe.FindStringSubmatch(detailURL)
	if len(idm) < 2 {
		return "", nil
	}
	id := idm[1]
	if err := p.reserveView(ctx, owner); err != nil {
		return "", err
	}
	cookie := p.getCookie()
	host := strings.TrimRight(requestHost(p.config().Kinozal), "/")
	reqURL := host + "/get_srv_details.php?id=" + id + "&action=2"
	if err := ctx.Err(); err != nil {
		p.refundView(ctx, owner)
		return "", err
	}
	// GET, not POST. The id and action are already in the query string, so the
	// form body this used to send was pure duplication — and a POST is the one
	// shape that goes wrong on the browser path: flaresolverr's request.post
	// in a shared Chromium session can answer with the previous browse tab
	// instead of this response. Upstream's own comment says the same
	// (KinozalSyncService.cs: "request.post is flaky in the shared Chromium
	// session"), and kinozal's stale-tab behaviour is documented here already.
	//
	// It does **not** change the daily view limit below. Measured 2026-11-13
	// against the live site with one session, two ids and both methods in
	// crossed order: GET and POST returned the identical quota message every
	// time. The method is not the variable, whatever issue #5 hoped.
	res, err := p.Fetcher.Do(reqURL, p.config().Kinozal, core.FetchOptions{
		Context:      ctx,
		Method:       http.MethodGet,
		ExtraCookie:  cookie,
		UserAgent:    kinozalUA(p.config().Kinozal),
		ExtraHeaders: kinozalHeaders(host),
	})
	if err != nil {
		p.refundView(ctx, owner)
		log.Printf("kinozal: resolveMagnet id=%s error: %v", id, err)
		return "", err
	}
	// Sniff the encoding on the bytes, not on a success marker. This used to
	// CP1251-decode anything that did not contain "Инфо хеш" — which is every
	// failure body by definition — so a UTF-8 error message came out as
	// mojibake in the log. get_srv_details.php serves UTF-8 where browse pages
	// stay CP1251, so the failure path was the one that always got it wrong.
	text := decodeKinozalBody(res.Body)
	if m := hashRe.FindStringSubmatch(text); len(m) > 1 {
		h := strings.TrimSpace(m[1])
		if h != "" {
			return "magnet:?xt=urn:btih:" + h, nil
		}
	}
	// The daily view limit is an account cap and looks the same on every row,
	// so it is named once per run rather than per row. Reported as an error
	// the caller can recognise, because "no magnet" and "the account has run
	// out of views for today" need completely different responses — one is a
	// broken row, the other is nothing the code can fix.
	if viewLimitRe.MatchString(text) {
		p.refundView(ctx, owner)
		return "", p.handleViewLimit(ctx, text)
	}
	p.refundView(ctx, owner)
	if len(text) < 500 {
		log.Printf("kinozal: resolveMagnet id=%s FAILED status=%d cookie=[%s] body=%q", id, res.StatusCode, core.CookieNames(cookie), text)
	} else {
		log.Printf("kinozal: resolveMagnet id=%s FAILED status=%d cookie=[%s] bodyLen=%d", id, res.StatusCode, core.CookieNames(cookie), len(text))
	}
	return "", nil
}

func (p *Parser) fetchBrowse(ctx context.Context, cat string, page int, arg string) (string, error) {
	rawURL := fmt.Sprintf("%s/browse.php?c=%s&page=%d%s", strings.TrimRight(requestHost(p.config().Kinozal), "/"), cat, page, arg)
	data, status, err := p.Fetcher.DownloadContext(ctx, rawURL, p.downloadSettings())
	if err != nil {
		return "", err
	}
	text := decodeKinozalBody(data)
	if status < 200 || status >= 300 {
		// Never ("", nil). browse.php answers 403 for a Cloudflare challenge and
		// 302 to login.php?m=5 for a guest; both used to return an empty body
		// with no error, after which parsePage returned (nil, nil) and the run
		// reported `ok fetched=0 failed=0` for all 25 categories — byte-identical
		// to a quiet day. Measured in production 2026-09-27 with a session saved
		// the day before.
		return "", fmt.Errorf("kinozal: browse.php c=%s page=%d answered HTTP %d", cat, page, status)
	}
	return text, nil
}

// loggedIn proves the session from the page itself. Positive evidence first: the
// logout affordance. If that is missing, a body that is unmistakably a browse
// listing still counts as authorized — kinozal bounces guests to login.php, so a
// real listing means we are in, and insisting on the marker alone would put every
// page into a re-login loop the day kinozal renames it. That is the two-sided
// rule from CLAUDE.md, applied in the direction this check needs.
func loggedIn(body string) (ok, markerMissing bool) {
	if strings.Contains(body, ">Выход</a>") {
		return true, false
	}
	if kinozalTitleRe.MatchString(body) && len(rowSplitRe.Split(body, -1)) > 1 {
		return true, true
	}
	return false, false
}

// authorize proves the session once, before the run, instead of letting all 25
// categories discover it separately and report nothing. A dead session is one
// named failure (`work_login`, HTTP 500) rather than a clean zero.
func (p *Parser) authorize(ctx context.Context) error {
	probe := func() (string, error) { return p.fetchBrowse(ctx, parseCats[0], 0, "") }

	body, err := probe()
	if err == nil {
		if ok, renamed := loggedIn(body); ok {
			if renamed {
				log.Printf("kinozal: authorized, but the >Выход</a> marker is gone — the listing itself was used as proof")
			}
			return nil
		}
	} else {
		log.Printf("kinozal: authorization probe failed: %v", err)
	}

	// A saved session going stale overnight is the common case, so spend one
	// re-login on it and then demand proof again.
	if lerr := p.takeLogin(ctx); lerr != nil {
		return lerr
	}
	body, err = probe()
	if err != nil {
		return fmt.Errorf("kinozal: browse.php still unreachable after a fresh login: %w: %w",
			core.ErrNotAuthorized, err)
	}
	if ok, _ := loggedIn(body); !ok {
		return fmt.Errorf("kinozal: browse.php is served to a guest even after a fresh login: %w",
			core.ErrNotAuthorized)
	}
	return nil
}

// relogin re-authenticates from the middle of a run. The login cooldown is not
// an error here: "we tried a moment ago" means the session cannot be refreshed
// right now, which the caller handles by proving the page instead.
func (p *Parser) relogin(ctx context.Context) error {
	if err := p.takeLogin(ctx); err != nil && !errors.Is(err, errLoginCooldown) {
		return err
	}
	return nil
}

// errLoginCooldown marks the "we tried recently, wait" branch so a caller doing
// a best-effort re-login can stay quiet about it. Without it the mid-run
// retry in parsePage logs once per page for the whole cooldown.
var errLoginCooldown = fmt.Errorf("kinozal: login on cooldown: %w", core.ErrNotAuthorized)

const (
	// loginCooldown throttles ordinary retries; loginCFCooldown is longer
	// because a challenged POST means the credentials were never checked, so
	// hammering it only feeds Cloudflare more samples.
	loginCooldown   = 2 * time.Minute
	loginCFCooldown = 15 * time.Minute
)

func (p *Parser) noteLoginCooldown(d time.Duration, reason string) {
	p.cookieMu.Lock()
	p.loginBlockUntil = time.Now().Add(d)
	p.loginBlockReason = reason
	p.cookieMu.Unlock()
}

func (p *Parser) takeLogin(ctx context.Context) error {
	host := strings.TrimRight(requestHost(p.config().Kinozal), "/")
	if host == "" || strings.TrimSpace(p.config().Kinozal.Login.U) == "" {
		return fmt.Errorf("kinozal: login is not configured: %w", core.ErrNotAuthorized)
	}

	p.cookieMu.Lock()
	if until := p.loginBlockUntil; time.Now().Before(until) {
		reason := p.loginBlockReason
		p.cookieMu.Unlock()
		return fmt.Errorf("kinozal: not retrying login for %s — %s: %w",
			time.Until(until).Round(time.Second), reason, core.ErrNotAuthorized)
	}
	if since := time.Since(p.lastLoginAttempt); since < loginCooldown {
		p.cookieMu.Unlock()
		// Returning nil here made a cooldown indistinguishable from a
		// successful login, after which requireLogin blamed "login produced no
		// session cookie" — a different failure with a different fix.
		return fmt.Errorf("%w for %s", errLoginCooldown, (loginCooldown - since).Round(time.Second))
	}
	p.lastLoginAttempt = time.Now()
	p.cookieMu.Unlock()

	loginURL := host + "/takelogin.php"
	log.Printf("kinozal: attempting login to %s as %s", host, p.config().Kinozal.Login.U)

	// takelogin.php sits behind the same Cloudflare managed challenge as the
	// rest of the site. Measured 2026-09-26 with this parser's own User-Agent:
	// takelogin.php, login.php and browse.php all answer 403 carrying
	// cf_chl_opt. This POST used to go out on a raw net/http client, which can
	// hold no cf_clearance and does not impersonate Chrome's ClientHello — so
	// it was answered by the interstitial every time and the credentials never
	// reached kinozal. Login was not failing; it was structurally impossible,
	// and because browse.php then 302s a guest to login.php, whose body carries
	// no brand title, parsePage returned (nil, nil) and the run reported
	// fetched=0 failed=0 — a silent zero for every category.
	//
	// Route it through Fetcher, which carries both the clearance and the Chrome
	// TLS fingerprint. Set-Cookie off the 302 arrives in FetchResult.Header and
	// FetchOptions.NoRedirect keeps the redirect unfollowed, which were the two
	// things that used to require the raw client.
	ua := kinozalUA(p.config().Kinozal)
	postCookie := strings.TrimSpace(p.config().Kinozal.Cookie)
	if flareCookie, flareUA := p.Fetcher.GetFlareCookiesContext(ctx, loginURL); flareCookie != "" {
		postCookie = core.MergeCookieStrings(postCookie, flareCookie)
		if ua == "" {
			ua = flareUA
		}
		log.Printf("kinozal: login using cf_clearance from flaresolverr")
	}

	form := url.Values{}
	form.Set("username", p.config().Kinozal.Login.U)
	form.Set("password", p.config().Kinozal.Login.P)
	form.Set("returnto", "")

	tracker := p.config().Kinozal
	tracker.Cookie = postCookie
	// Ask for standard mode, but do not rely on getting it: Do re-promotes any
	// domain in the CF auto-detect registry, and kinozal.guru is in it. Both
	// routes end in the same place for a non-GET — Do's flare branch merges the
	// cached clearance and then issues a plain POST over the impersonating
	// client — so the request is correct either way. What matters is that it is
	// never the raw net/http client this function used to build.
	tracker.FetchMode = "standard"
	res, err := p.Fetcher.Do(loginURL, tracker, core.FetchOptions{
		Context:      ctx,
		Method:       http.MethodPost,
		Body:         []byte(form.Encode()),
		ContentType:  "application/x-www-form-urlencoded",
		UserAgent:    ua,
		NoRedirect:   true,
		ExtraHeaders: kinozalHeaders(host),
	})
	if err != nil {
		return fmt.Errorf("kinozal: login HTTP error: %w", err)
	}
	log.Printf("kinozal: login response status=%d cf-mitigated=%q",
		res.StatusCode, res.Header.Get("Cf-Mitigated"))
	if p.acceptLoginCookies(res.Header.Values("Set-Cookie")) {
		return nil
	}

	// Tell "Cloudflare never let us reach kinozal" apart from "kinozal rejected
	// these credentials" — they need completely different fixes.
	if res.Header.Get("Cf-Mitigated") == "challenge" || looksLikeCFChallenge(decodeKinozalBody(res.Body)) {
		log.Printf("kinozal: login POST was challenged by cloudflare — retrying through the browser")
		cookies, berr := p.loginViaBrowser(ctx, loginURL, form.Encode(), postCookie)
		if berr != nil {
			log.Printf("kinozal: browser login failed: %v", berr)
		} else if p.acceptLoginCookies(cookies) {
			return nil
		}
		p.noteLoginCooldown(loginCFCooldown, "cloudflare challenge on the login form")
		return fmt.Errorf("kinozal: login blocked by a cloudflare challenge, credentials were never checked: %w",
			core.ErrNotAuthorized)
	}
	// Names only: `pass` is the session credential itself.
	return fmt.Errorf("kinozal: takelogin.php set [%s], need uid+pass: %w",
		core.CookieNames(res.Header.Values("Set-Cookie")...), core.ErrNotAuthorized)
}

// acceptLoginCookies stores a session if the response actually carried one.
// Shared by both login routes — the HTTP POST and the browser form — so they
// cannot drift on what counts as success or on what gets persisted.
func (p *Parser) acceptLoginCookies(setCookies []string) bool {
	uid, pass := "", ""
	for _, line := range setCookies {
		if uid == "" && strings.Contains(line, "uid=") {
			if m := inlineReC4d16cRe.FindStringSubmatch(line); len(m) > 1 {
				uid = m[1]
			}
		}
		if pass == "" && strings.Contains(line, "pass=") {
			if m := inlineReF31405Re.FindStringSubmatch(line); len(m) > 1 {
				pass = m[1]
			}
		}
	}
	if uid == "" || pass == "" {
		return false
	}
	cookie := fmt.Sprintf("uid=%s; pass=%s;", uid, pass)
	p.cookieMu.Lock()
	p.cookie = cookie
	p.loginBlockUntil = time.Time{}
	p.loginBlockReason = ""
	p.cookieMu.Unlock()
	_ = core.DefaultSessionStore().SaveAuth(p.domainKey(), cookie)
	log.Printf("kinozal: login OK — got uid+pass cookies")
	return true
}

// loginViaBrowser submits the credentials in the browser that earned the
// clearance, which sidesteps a challenged POST by construction.
func (p *Parser) loginViaBrowser(ctx context.Context, loginURL, postData, cookie string) ([]string, error) {
	cookieStr, _, err := p.Fetcher.PostViaBrowser(ctx, loginURL, postData, cookie)
	if err != nil {
		return nil, err
	}
	// PostViaBrowser hands back the jar as one "a=1; b=2" string, while
	// acceptLoginCookies reads Set-Cookie lines. Splitting keeps one parser for
	// both routes.
	parts := strings.Split(cookieStr, ";")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out, nil
}

// decodeKinozalBody picks the right charset, and does it by looking at the
// bytes rather than at what the decoded text happens to contain.
//
// Three body shapes arrive here and the byte test settles all of them: an
// origin page is CP1251 and is not valid UTF-8; a CF interstitial is UTF-8; a
// body that came back through flaresolverr was already decoded by the browser,
// so it is UTF-8 too. Cyrillic CP1251 is high bytes with no valid UTF-8
// sequences, which makes utf8.Valid a reliable discriminator rather than a
// guess.
//
// It used to CP1251-decode first and keep that only if the result looked like a
// kinozal *browse* page ("Кинозал" or the brand title). That worked for
// listings and failed for everything else: get_srv_details.php serves UTF-8 and
// carries neither marker, and resolveMagnet had a second copy of the idea
// keyed on "Инфо хеш" — absent from every failure body by definition — so an
// error message came out as mojibake in the log, which is how a plain daily
// view limit read as a decoding bug (see issue #5).
func decodeKinozalBody(body []byte) string {
	if utf8.Valid(body) {
		return string(body)
	}
	return core.DecodeCP1251(body)
}

// requireLogin resolves a session and names the reason when it cannot, so every
// entrypoint fails the same way. takeLogin now wraps core.ErrNotAuthorized with
// its own cause — a cooldown, a Cloudflare challenge or refused credentials are
// three different problems — so it is propagated rather than re-wrapped, which
// used to flatten all of them into "login failed".
func (p *Parser) requireLogin(ctx context.Context) error {
	if p.getCookie() != "" {
		return nil
	}
	if err := p.takeLogin(ctx); err != nil {
		return err
	}
	if p.getCookie() == "" {
		return fmt.Errorf("kinozal: login produced no session cookie: %w", core.ErrNotAuthorized)
	}
	return nil
}

func (p *Parser) getCookie() string {
	p.cookieMu.Lock()
	defer p.cookieMu.Unlock()
	if strings.TrimSpace(p.cookie) != "" {
		return p.cookie
	}
	if strings.TrimSpace(p.config().Kinozal.Cookie) != "" {
		return strings.TrimSpace(p.config().Kinozal.Cookie)
	}
	return ""
}

// kinozalUA is the User-Agent for standard-mode requests. Empty means "let
// Fetcher pick", which is the right default: defaultUserAgent is pinned to the
// tls-client's Chrome impersonation profile, and the two have to agree or CF
// sees a Go handshake claiming to be Chrome. What used to sit here instead was
// a hardcoded Chrome/99.0.4844.51 — 47 majors behind the profile, and a
// standing contradiction on every request that carried it.
func kinozalUA(cfg app.TrackerSettings) string {
	return strings.TrimSpace(cfg.UserAgent)
}

// kinozalHeaders is the browser-ish header set kinozal expects, shared by the
// login POST and the magnet lookup so the two cannot drift.
func kinozalHeaders(host string) map[string]string {
	host = strings.TrimRight(host, "/")
	return map[string]string{
		"Cache-Control":             "no-cache",
		"Pragma":                    "no-cache",
		"DNT":                       "1",
		"Origin":                    host,
		"Referer":                   host + "/",
		"Upgrade-Insecure-Requests": "1",
	}
}

// looksLikeCFChallenge reports a Cloudflare interstitial. The brand guard comes
// first for the same reason rutracker's does: a cleared kinozal page still
// loads CF's JS-detection beacon, so a marker-only check would call every
// successful fetch a challenge.
func looksLikeCFChallenge(body string) bool {
	if kinozalTitleRe.MatchString(body) {
		return false
	}
	return strings.Contains(body, "cf_chl_opt") ||
		strings.Contains(body, "orchestrate/chl_page") ||
		strings.Contains(body, "<title>Just a moment")
}

func (p *Parser) loadTasks() error {
	tasks, err := common.LoadTasks[map[string]map[string][]Task](p.DataDir, "kinozal")
	if err != nil {
		return err
	}
	if tasks == nil {
		tasks = map[string]map[string][]Task{}
	}
	p.tasks = tasks
	return nil
}
func (p *Parser) saveTasksLocked() error {
	if p.tasks == nil {
		p.tasks = map[string]map[string][]Task{}
	}
	return common.SaveTasks(p.DataDir, "kinozal", p.tasks)
}

func cloneTasks(src map[string]map[string][]Task) map[string]map[string][]Task {
	return common.CloneNestedTaskMap(src)
}
func (t Task) UpdatedToday(loc *time.Location) bool {
	tm := parseTaskTime(t.UpdateTime, loc)
	if tm.IsZero() {
		return false
	}
	now := time.Now().In(loc)
	y1, m1, d1 := tm.Date()
	y2, m2, d2 := now.Date()
	return y1 == y2 && m1 == m2 && d1 == d2
}
func (t *Task) MarkToday(loc *time.Location) {
	if loc == nil {
		loc = time.Local
	}
	now := time.Now().In(loc)
	t.UpdateTime = time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc).Format(time.RFC3339)
}
func parseTaskTime(s string, loc *time.Location) time.Time {
	if strings.TrimSpace(s) == "" {
		return time.Time{}
	}
	layouts := []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05", "2006-01-02 15:04:05", "2006-01-02"}
	for _, layout := range layouts {
		if tm, err := time.Parse(layout, s); err == nil {
			if loc != nil {
				return tm.In(loc)
			}
			return tm
		}
		if loc != nil {
			if tm, err := time.ParseInLocation(layout, s, loc); err == nil {
				return tm
			}
		}
	}
	return time.Time{}
}

func parseTitle(cat, title, row string) (string, string, int) {
	var name, original string
	relased := 0
	if movieCategory(cat) {
		if g := movieMainRe.FindStringSubmatch(title); len(g) > 5 {
			name = strings.TrimSpace(g[1])
			original = strings.TrimSpace(g[3])
			relased, _ = strconv.Atoi(strings.TrimSpace(g[5]))
		} else if g := movieShortRe.FindStringSubmatch(title); len(g) > 2 {
			name = strings.TrimSpace(g[1])
			relased, _ = strconv.Atoi(strings.TrimSpace(g[2]))
		}
	} else if cat == "45" || cat == "22" {
		if strings.Contains(row, "сезон") {
			if g := rusSeasonRe.FindStringSubmatch(title); len(g) > 4 {
				name = strings.TrimSpace(g[1])
				relased, _ = strconv.Atoi(strings.TrimSpace(g[4]))
			}
		} else if g := rusSeriesRe.FindStringSubmatch(title); len(g) > 4 {
			name = strings.TrimSpace(g[1])
			relased, _ = strconv.Atoi(strings.TrimSpace(g[4]))
		}
	} else if cat == "46" || cat == "21" || cat == "20" {
		if strings.Contains(row, "сезон") {
			if g := forSeasonRe.FindStringSubmatch(title); len(g) > 5 {
				name = strings.TrimSpace(g[1])
				original = strings.TrimSpace(g[4])
				relased, _ = strconv.Atoi(strings.TrimSpace(g[5]))
			}
		} else if g := forSeriesRe.FindStringSubmatch(title); len(g) > 5 {
			name = strings.TrimSpace(g[1])
			original = strings.TrimSpace(g[4])
			relased, _ = strconv.Atoi(strings.TrimSpace(g[5]))
		} else if g := forShortRe.FindStringSubmatch(title); len(g) > 3 {
			name = strings.TrimSpace(g[1])
			original = strings.TrimSpace(g[2])
			relased, _ = strconv.Atoi(strings.TrimSpace(g[3]))
		}
	} else if cat == "49" || cat == "50" {
		if g := tvMainRe.FindStringSubmatch(title); len(g) > 4 {
			name = strings.TrimSpace(g[1])
			original = strings.TrimSpace(g[3])
			relased, _ = strconv.Atoi(strings.TrimSpace(g[4]))
		} else if g := tvShortRe.FindStringSubmatch(title); len(g) > 3 {
			name = strings.TrimSpace(g[1])
			relased, _ = strconv.Atoi(strings.TrimSpace(g[3]))
		}
	}
	return strings.TrimSpace(name), strings.TrimSpace(original), relased
}
func movieCategory(cat string) bool {
	switch cat {
	case "8", "6", "15", "17", "35", "39", "13", "14", "24", "11", "9", "47", "18", "37", "12", "10", "7", "16":
		return true
	default:
		return false
	}
}
func categoryTypes(cat string) []string {
	switch cat {
	case "8", "6", "15", "17", "35", "39", "13", "14", "24", "11", "9", "47", "18", "37", "12", "10", "7", "16":
		return []string{"movie"}
	case "45", "46":
		return []string{"serial"}
	case "49", "50":
		return []string{"tvshow"}
	case "21", "22":
		return []string{"multfilm", "multserial"}
	case "20":
		return []string{"anime"}
	default:
		return nil
	}
}
func fallbackName(title string) string {
	parts := fallbackSplitRe.Split(title, -1)
	if len(parts) == 0 {
		return strings.TrimSpace(title)
	}
	return strings.TrimSpace(parts[0])
}
func requestHost(cfg app.TrackerSettings) string {
	if strings.TrimSpace(cfg.Alias) != "" {
		return strings.TrimSpace(cfg.Alias)
	}
	return strings.TrimSpace(cfg.Host)
}

var kinozalBadNameReplacer = strings.NewReplacer("Ванда/Вижн ", "ВандаВижн ", "Ё", "Е", "ё", "е")

func replaceBadNames(s string) string {
	return kinozalBadNameReplacer.Replace(s)
}
func parseCreateTime(line, format string) time.Time {
	line = strings.ToLower(strings.TrimSpace(line))
	for _, p := range monthSubsts {
		line = p.re.ReplaceAllString(line, p.to)
	}
	if dateLeadingZero.MatchString(line) {
		line = "0" + line
	}
	layouts := []string{format, "02.01.2006 15:04:05", "02.01.2006 15:04", "02.01.2006"}
	for _, layout := range layouts {
		if tm, err := time.ParseInLocation(layout, line, time.Local); err == nil {
			return tm
		}
	}
	return time.Time{}
}
func fileTime(t storage.TorrentDetails) time.Time {
	if tm, ok := t["updateTime"].(time.Time); ok {
		return tm
	}
	return time.Now()
}
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
func isDisabled(list []string, name string) bool {
	for _, v := range list {
		if strings.EqualFold(strings.TrimSpace(v), name) {
			return true
		}
	}
	return false
}
func asString(v any) string { return convert.String(v) }

// liveSearchRows caps one on-demand search. Each row costs a details-page
// fetch for its magnet, and those are resolved concurrently below — a handful
// fits the client's budget, a full page of 50 does not.
//
// Kept small because those views are the account's daily allowance (~200, by
// rank): a live search spends from the same pot the sweep needs for its new
// rows, so a client browsing titles must not be able to eat a day's worth in a
// few minutes.
const liveSearchRows = 4

// Fallback categories for a search row: kinozal's search page does not say
// which section a result came from, and both the title regexes and the type
// list are keyed by category. "45" is the Russian-serials section, "8" the
// movies one.
const (
	liveSerialCat = "45"
	liveMovieCat  = "8"
)

// quickSearchCat guesses the kinozal category of a search row. A season marker
// in the title is what separates a serial from a movie.
func quickSearchCat(title string) string {
	if serialWordsRe.MatchString(title) {
		return liveSerialCat
	}
	return liveMovieCat
}

// QuickSearch looks the query up on kinozal right now: one search page, a page
// of rows, magnets resolved from the details pages in parallel, everything
// stored through the ordinary save path.
func (p *Parser) QuickSearch(ctx context.Context, query string) (int, error) {
	return p.QuickSearchHinted(ctx, query, search.LiveSearchHint{})
}

// QuickSearchHinted is QuickSearch with the client's card filters.
func (p *Parser) QuickSearchHinted(ctx context.Context, query string, hint search.LiveSearchHint) (int, error) {
	// The daily view cap is the account's, not the sweep's: while it is in
	// force a search would only produce rows without magnets, so it does not
	// send anything at all and says why it is waiting.
	if err := p.viewLimitErr(); err != nil {
		return 0, err
	}
	p.rateLimited.Store(false)
	host := strings.TrimRight(requestHost(p.config().Kinozal), "/")
	if host == "" {
		return 0, fmt.Errorf("kinozal: host is not configured")
	}
	rawURL := host + "/browse.php?s=" + url.QueryEscape(strings.TrimSpace(query))
	data, status, err := p.Fetcher.DownloadContext(ctx, rawURL, p.downloadSettings())
	if err != nil {
		return 0, err
	}
	if status < 200 || status >= 300 {
		return 0, fmt.Errorf("kinozal: search answered HTTP %d", status)
	}
	htmlBody := decodeKinozalBody(data)
	// Guests are bounced to login.php, which answers 200 with the login form:
	// the only way to tell is whether the page is a real listing.
	if htmlBody == "" || !kinozalTitleRe.MatchString(htmlBody) {
		return 0, core.ErrNotAuthorized
	}
	items := parseRowsHTML(strings.TrimRight(p.config().Kinozal.Host, "/"), htmlBody, quickSearchCat)
	if len(items) == 0 {
		// The page title is what separates "nothing matched" from "the tracker
		// answered something else entirely" — a challenge, a throttle, a login
		// form — in one line of log.
		log.Printf("kinozal: quicksearch query=%q parsed 0 rows from %d bytes (page title %q)",
			query, len(htmlBody), pageTitle(htmlBody))
		return 0, nil
	}
	rawRows := len(items)
	items = search.SelectLiveCandidates(items, liveSearchRows, query, hint)
	if len(items) == 0 {
		log.Printf("kinozal: quicksearch query=%q parsed %d rows, 0 relevant", query, rawRows)
		return 0, nil
	}
	liveErr := p.resolveLiveMagnetsErr(ctx, items)
	added, updated, skipped, failed, err := p.saveTorrentsWithOwner(ctx, items, storage.QuotaOwnerLive)
	if added+updated == 0 {
		log.Printf("kinozal: quicksearch query=%q rows=%d added=%d updated=%d skipped=%d failed=%d err=%v", query, len(items), added, updated, skipped, failed, err)
	}
	// The cap or the reserved 20% can end in the middle of the batch: report
	// the wait rather than a quiet zero, so the caller comes back later.
	if added+updated == 0 {
		if capErr := p.viewLimitErr(); capErr != nil {
			return 0, capErr
		}
		if liveErr != nil {
			return 0, liveErr
		}
	}
	return added + updated, err
}

// downloadSettings is the tracker config with the session cookie attached —
// kinozal serves listings and search results only to a logged-in session.
func (p *Parser) downloadSettings() app.TrackerSettings {
	ts := p.config().Kinozal
	if c := p.getCookie(); c != "" {
		ts.Cookie = c
	}
	return ts
}

// resolveLiveMagnets fetches the details pages a few at a time and writes the
// magnet into the record. saveTorrents would do the same one by one, which is
// fine for a sweep and far too slow for a search a client is waiting on; a row
// still without a magnet is skipped there.
func (p *Parser) resolveLiveMagnets(ctx context.Context, items []storage.TorrentDetails) {
	_ = p.resolveLiveMagnetsErr(ctx, items)
}

func (p *Parser) resolveLiveMagnetsErr(ctx context.Context, items []storage.TorrentDetails) error {
	// A row already stored with a magnet answers the repeated LAMPA request
	// from the index: resolving it again would spend one more view of the
	// account's daily quota for a magnet we already have.
	if p.DB != nil {
		buckets := make(map[string]map[string]storage.TorrentDetails)
		for i := range items {
			urlv := strings.TrimSpace(asString(items[i]["url"]))
			if urlv == "" || strings.TrimSpace(asString(items[i]["magnet"])) != "" {
				continue
			}
			key := p.DB.KeyDb(asString(items[i]["name"]), asString(items[i]["originalname"]))
			if strings.TrimSpace(key) == "" || key == ":" {
				continue
			}
			bucket, ok := buckets[key]
			if !ok {
				loaded, err := p.DB.OpenReadOrEmpty(key)
				if err != nil {
					continue
				}
				bucket = loaded
				buckets[key] = bucket
			}
			if existing, ok := bucket[urlv]; ok {
				if magnet := strings.TrimSpace(asString(existing["magnet"])); magnet != "" {
					items[i]["magnet"] = magnet
				}
			}
		}
	}
	const workers = 4
	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup
	var (
		errMu    sync.Mutex
		firstErr error
	)
	for i := range items {
		urlv := strings.TrimSpace(asString(items[i]["url"]))
		if urlv == "" || strings.TrimSpace(asString(items[i]["magnet"])) != "" {
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, urlv string) {
			defer wg.Done()
			defer func() { <-sem }()
			// resolveMagnet refuses on its own once the cap has answered, so
			// the remaining rows cost nothing: no request leaves the process.
			magnet, err := p.resolveMagnet(ctx, urlv, storage.QuotaOwnerLive)
			if err != nil {
				errMu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				errMu.Unlock()
				return
			}
			if magnet == "" {
				return
			}
			items[i]["magnet"] = magnet
		}(i, urlv)
	}
	wg.Wait()
	return firstErr
}

// pageTitle pulls the <title> out of a page for diagnostics. Empty when the
// page has none.
func pageTitle(body string) string {
	m := titleTagRe.FindStringSubmatch(body)
	if len(m) < 2 {
		return ""
	}
	return core.StripTagsAndCollapseSpaces(m[1])
}

var titleTagRe = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)

func (p *Parser) config() *app.Config {
	if c := p.liveConfig.Load(); c != nil {
		return c
	}
	return &p.Config
}

func (p *Parser) UpdateConfig(cfg app.Config) {
	old := p.config().Kinozal
	c := cfg
	p.liveConfig.Store(&c)
	if old.Host != cfg.Kinozal.Host || old.Alias != cfg.Kinozal.Alias ||
		old.Cookie != cfg.Kinozal.Cookie || old.Login != cfg.Kinozal.Login {
		p.cookieMu.Lock()
		p.cookie = ""
		p.lastLoginAttempt = time.Time{}
		p.loginBlockUntil = time.Time{}
		p.loginBlockReason = ""
		p.cookieMu.Unlock()
	}
	if p.Fetcher != nil {
		p.Fetcher.UpdateConfig(cfg)
	}
}
