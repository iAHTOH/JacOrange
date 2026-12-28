// Package torrentpier implements the two TorrentPier II trackers added to
// JacOrange: UzTracker and RuTracker.RU. Their search/listing markup is the
// same (Jackett definitions uzTracker.yml and rutracker-ru.yml), while login
// and category types are supplied by the thin wrapper packages.
package torrentpier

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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"jacorange/app"
	"jacorange/core"
	"jacorange/internal/convert"
	"jacorange/search"
	"jacorange/storage"
)

const browserUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/146.0.0.0 Safari/537.36"

const liveSearchRows = 20
const rateLimitHoldOff = 5 * time.Minute

// Options describes one TorrentPier II tracker.
type Options struct {
	Name         string
	Title        string
	Settings     func(*app.Config) *app.TrackerSettings
	AuthRequired bool
	LoginPath    string
	LoginCSRF    bool
	SearchPath   string
	Types        func(string) []string
}

type ParseResult struct {
	Fetched, Added, Updated, Skipped, Failed int
	Status                                   string
	PerCategory                              map[string]int
}

type Parser struct {
	Config     app.Config
	liveConfig atomic.Pointer[app.Config]
	DB         storage.Store
	DataDir    string
	Fetcher    *core.Fetcher
	opts       Options

	mu       sync.Mutex
	busy     bool
	loginMu  sync.Mutex
	gate     *core.LoginGate
	cookieMu sync.Mutex
	cookie   string
	cookieT  time.Time
	// Обход и live-поиск разделяют окно ожидания после отказа трекера.
	requestGate core.RateGate
}

func New(opts Options, cfg app.Config, db storage.Store, dataDir string) *Parser {
	p := &Parser{
		Config:  cfg,
		DB:      db,
		DataDir: dataDir,
		Fetcher: core.NewFetcher(cfg),
		opts:    opts,
		gate:    core.NewLoginGate(opts.Name),
	}
	domain := core.DomainFromHost(opts.Settings(&cfg).Host)
	if saved, savedT := core.DefaultSessionStore().LoadAuth(domain); saved != "" {
		p.cookie = saved
		p.cookieT = savedT
		log.Printf("%s: loaded saved cookie from disk (age=%s)", opts.Name, time.Since(savedT).Round(time.Second))
	}
	return p
}

func (p *Parser) config() *app.Config {
	if c := p.liveConfig.Load(); c != nil {
		return c
	}
	return &p.Config
}

func (p *Parser) settings() app.TrackerSettings {
	return *p.opts.Settings(p.config())
}

func (p *Parser) host() string {
	s := p.settings()
	if strings.TrimSpace(s.Alias) != "" {
		return strings.TrimRight(strings.TrimSpace(s.Alias), "/")
	}
	return strings.TrimRight(strings.TrimSpace(s.Host), "/")
}

func (p *Parser) domain() string {
	return core.DomainFromHost(p.settings().Host)
}

func (p *Parser) UpdateConfig(cfg app.Config) {
	old := p.settings()
	c := cfg
	p.liveConfig.Store(&c)
	next := *p.opts.Settings(&c)
	if old.Host != next.Host || old.Alias != next.Alias || old.Cookie != next.Cookie || old.Login != next.Login {
		p.cookieMu.Lock()
		p.cookie = ""
		p.cookieT = time.Time{}
		p.cookieMu.Unlock()
	}
	if p.Fetcher != nil {
		p.Fetcher.UpdateConfig(cfg)
	}
}

func (p *Parser) getCookie() string {
	p.cookieMu.Lock()
	c := p.cookie
	p.cookieMu.Unlock()
	if c != "" {
		return c
	}
	return strings.TrimSpace(p.settings().Cookie)
}

func (p *Parser) invalidateCookie() {
	p.cookieMu.Lock()
	p.cookie = ""
	p.cookieT = time.Time{}
	p.cookieMu.Unlock()
	_ = core.DefaultSessionStore().DeleteAuth(p.domain())
}

func (p *Parser) hasCredentials() bool {
	s := p.settings()
	return strings.TrimSpace(s.Login.U) != "" && strings.TrimSpace(s.Login.P) != ""
}

func (p *Parser) ensureLogin(ctx context.Context) error {
	p.loginMu.Lock()
	defer p.loginMu.Unlock()
	if p.getCookie() != "" {
		return nil
	}
	if !p.opts.AuthRequired && !p.hasCredentials() {
		return nil
	}
	if !p.hasCredentials() {
		return fmt.Errorf("%s: login is not configured: %w", p.opts.Name, core.ErrNotAuthorized)
	}
	if err := p.gate.HoldOff(); err != nil {
		return err
	}
	return p.gate.Note(p.takeLoginLocked(ctx))
}

func (p *Parser) reauthenticate(ctx context.Context) error {
	p.loginMu.Lock()
	defer p.loginMu.Unlock()
	if !p.hasCredentials() {
		return fmt.Errorf("%s: session rejected and login is not configured: %w", p.opts.Name, core.ErrNotAuthorized)
	}
	if err := p.gate.HoldOff(); err != nil {
		return err
	}
	return p.gate.Note(p.takeLoginLocked(ctx))
}

func setCookiesFromHeaders(headers http.Header) string {
	var parts []string
	for _, line := range headers.Values("Set-Cookie") {
		if kv := strings.SplitN(line, ";", 2)[0]; strings.TrimSpace(kv) != "" {
			parts = append(parts, strings.TrimSpace(kv))
		}
	}
	return strings.Join(parts, "; ")
}

var inputValueRe = regexp.MustCompile(`(?is)\bvalue=["']([^"']*)["']`)

func htmlInputValue(body, name string) string {
	re := regexp.MustCompile(`(?is)<input\b[^>]*\bname=["']` + regexp.QuoteMeta(name) + `["'][^>]*>`)
	m := re.FindString(body)
	if m == "" {
		return ""
	}
	v := inputValueRe.FindStringSubmatch(m)
	if len(v) > 1 {
		return html.UnescapeString(v[1])
	}
	return ""
}

func (p *Parser) takeLoginLocked(ctx context.Context) error {
	host := p.host()
	if host == "" {
		return fmt.Errorf("%s: host is not configured: %w", p.opts.Name, core.ErrNotAuthorized)
	}
	s := p.settings()
	if strings.TrimSpace(s.Login.U) == "" || strings.TrimSpace(s.Login.P) == "" {
		return fmt.Errorf("%s: login is not configured: %w", p.opts.Name, core.ErrNotAuthorized)
	}
	loginPath := p.opts.LoginPath
	if loginPath == "" {
		loginPath = "/login.php"
	}
	loginURL := host + loginPath
	ua := strings.TrimSpace(s.UserAgent)
	if ua == "" {
		ua = browserUA
	}
	cookieJar := ""
	if fc, fua := p.Fetcher.GetFlareCookiesContext(ctx, loginURL); fc != "" {
		cookieJar = fc
		if s.UserAgent == "" && fua != "" {
			ua = fua
		}
	}

	// The login page carries the CSRF token and session cookie for UzTracker;
	// fetching it first is also harmless for RuTracker.RU's phpBB form.
	ts := s
	ts.Cookie = ""
	pageRes, err := p.Fetcher.GetExtContext(ctx, loginURL, ts, cookieJar, ua)
	if err != nil {
		return fmt.Errorf("%s: login form request: %w", p.opts.Name, err)
	}
	if pageRes.StatusCode >= 400 {
		return fmt.Errorf("%s: login form HTTP %d: %w", p.opts.Name, pageRes.StatusCode, core.ErrNotAuthorized)
	}
	cookieJar = core.MergeCookieStrings(cookieJar, setCookiesFromHeaders(pageRes.Header))
	loginPage := string(pageRes.Body)

	token := ""
	if p.opts.LoginCSRF {
		token = htmlInputValue(loginPage, "_token")
		if token == "" {
			return fmt.Errorf("%s: login form has no _token field: %w", p.opts.Name, core.ErrNotAuthorized)
		}
	}
	form := url.Values{
		"login_username": {s.Login.U},
		"login_password": {s.Login.P},
		"login":          {"Вход"},
		"autologin":      {"1"},
		"redirect":       {"/"},
	}
	if token != "" {
		form.Set("_token", token)
	}
	postTS := s
	postTS.Cookie = cookieJar
	postTS.FetchMode = "standard"
	res, err := p.Fetcher.Do(loginURL, postTS, core.FetchOptions{
		Context:     ctx,
		Method:      http.MethodPost,
		Body:        []byte(form.Encode()),
		ContentType: "application/x-www-form-urlencoded",
		UserAgent:   ua,
		NoRedirect:  true,
		ExtraHeaders: map[string]string{
			"Referer": loginURL,
			"Origin":  host,
		},
	})
	if err != nil {
		return fmt.Errorf("%s: login POST: %w", p.opts.Name, err)
	}
	postCookies := setCookiesFromHeaders(res.Header)
	merged := core.MergeCookieStrings(cookieJar, postCookies)
	text := string(res.Body)
	if strings.Contains(text, "table.error") || strings.Contains(text, "table class=\"error\"") {
		return fmt.Errorf("%s: login rejected: %w", p.opts.Name, core.ErrNotAuthorized)
	}
	if res.StatusCode >= 400 {
		return fmt.Errorf("%s: login HTTP %d: %w", p.opts.Name, res.StatusCode, core.ErrNotAuthorized)
	}
	if postCookies == "" && merged == cookieJar {
		return fmt.Errorf("%s: login returned no session cookie: %w", p.opts.Name, core.ErrNotAuthorized)
	}
	p.cookieMu.Lock()
	p.cookie = merged
	p.cookieT = time.Now()
	p.cookieMu.Unlock()
	if err := core.DefaultSessionStore().SaveAuth(p.domain(), merged); err != nil {
		log.Printf("%s: save session cookie: %v", p.opts.Name, err)
	}
	log.Printf("%s: login OK, cookies=[%s]", p.opts.Name, core.CookieNames(merged))
	return nil
}

var loginFormRe = regexp.MustCompile(`(?is)name=["']login_username["']`)

func looksLikeLoginForm(body string) bool {
	return loginFormRe.MatchString(body) && !strings.Contains(body, `id="tor_`)
}

func (p *Parser) fetchBytes(ctx context.Context, rawURL string) ([]byte, error) {
	if err := p.requestGate.Err(p.opts.Name); err != nil {
		return nil, err
	}
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if attempt == 0 {
			if err := p.ensureLogin(ctx); err != nil {
				return nil, err
			}
		} else {
			if err := p.reauthenticate(ctx); err != nil {
				return nil, err
			}
		}
		ts := p.settings()
		cookie := p.getCookie()
		data, status, err := p.Fetcher.DownloadExtContext(ctx, rawURL, ts, cookie, browserUA)
		if err != nil {
			lastErr = err
			return nil, fmt.Errorf("%s: fetch %s: %w", p.opts.Name, rawURL, err)
		}
		if status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable {
			if p.requestGate.Block(rateLimitHoldOff, "HTTP "+strconv.Itoa(status)) {
				log.Printf("%s: HTTP %d — запросы приостановлены на %s", p.opts.Name, status, rateLimitHoldOff)
			}
			return nil, p.requestGate.Err(p.opts.Name)
		}
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			lastErr = core.ErrNotAuthorized
			if attempt == 0 && p.hasCredentials() {
				log.Printf("%s: %s answered HTTP %d — re-authenticating", p.opts.Name, rawURL, status)
				p.invalidateCookie()
				p.Fetcher.InvalidateSession(p.host())
				continue
			}
			return nil, fmt.Errorf("%s: HTTP %d: %w", p.opts.Name, status, core.ErrNotAuthorized)
		}
		if status < 200 || status >= 300 {
			return nil, fmt.Errorf("%s: HTTP %d for %s", p.opts.Name, status, rawURL)
		}
		text := string(data)
		if looksLikeLoginForm(text) {
			lastErr = core.ErrNotAuthorized
			if attempt == 0 && p.hasCredentials() {
				log.Printf("%s: %s served login form — re-authenticating", p.opts.Name, rawURL)
				p.invalidateCookie()
				p.Fetcher.InvalidateSession(p.host())
				continue
			}
			return nil, fmt.Errorf("%s: session is not authorized: %w", p.opts.Name, core.ErrNotAuthorized)
		}
		return data, nil
	}
	return nil, lastErr
}

func (p *Parser) fetchPage(ctx context.Context, rawURL string) (string, error) {
	data, err := p.fetchBytes(ctx, rawURL)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func (p *Parser) searchURL(query string, page int) string {
	path := p.opts.SearchPath
	if path == "" {
		path = "tracker.php"
	}
	path = strings.TrimLeft(path, "/")
	q := url.Values{}
	q.Set("nm", strings.TrimSpace(query))
	q.Add("f[]", "-1")
	q.Set("prev_allw", "1")
	q.Set("prev_a", "0")
	q.Set("prev_dla", "0")
	q.Set("prev_dlc", "0")
	q.Set("prev_dld", "0")
	q.Set("prev_dlw", "0")
	q.Set("prev_my", "0")
	q.Set("prev_new", "0")
	q.Set("prev_sd", "0")
	q.Set("prev_da", "1")
	q.Set("prev_dc", "0")
	q.Set("prev_df", "1")
	q.Set("prev_ds", "0")
	q.Set("prev_tor_type", "0")
	q.Set("o", "1")
	q.Set("s", "2")
	q.Set("tm", "-1")
	q.Set("sns", "-1")
	q.Set("srg", "-1")
	q.Set("dc", "0")
	q.Set("df", "1")
	q.Set("da", "1")
	q.Set("ds", "0")
	q.Set("allw", "0")
	if page > 0 {
		q.Set("start", strconv.Itoa(page*50))
	}
	return p.host() + "/" + path + "?" + q.Encode()
}

var (
	rowRe          = regexp.MustCompile(`(?s)<tr[^>]*\bid="tor_[^"]*"[^>]*>.*?</tr>`)
	titleAnchorRe  = regexp.MustCompile(`(?s)<a\b[^>]*href=["'][^"']*(?:viewtopic\.php\?t=[^"']+|/threads/[^"']+\.[0-9]+)[^"']*["'][^>]*>(.*?)</a>`)
	detailsRe      = regexp.MustCompile(`(?is)href=["']([^"']*(?:viewtopic\.php\?t=[^"']+|/threads/[^"']+\.[0-9]+)[^"']*)["']`)
	topicIDRe      = regexp.MustCompile(`[?&]t=([0-9]+)`)
	threadIDRe     = regexp.MustCompile(`\.([0-9]+)$`)
	categoryRe     = regexp.MustCompile(`[?&]f=([0-9]+)`)
	forumPathRe    = regexp.MustCompile(`/forums/[^"'?#]+\.([0-9]+)`)
	anchorTagRe    = regexp.MustCompile(`(?is)<a\b[^>]*>`)
	hrefAttrRe     = regexp.MustCompile(`(?is)\bhref=["']([^"']*)["']`)
	classAttrRe    = regexp.MustCompile(`(?is)\bclass=["']([^"']*)["']`)
	magnetRe       = regexp.MustCompile(`(?is)href="(magnet:\?xt=[^"]+)"`)
	downloadRe     = regexp.MustCompile(`(?is)href=["']([^"']*/dl/[^"']+)["']`)
	cellRe         = regexp.MustCompile(`(?s)<td[^>]*>(.*?)</td>`)
	sizeLinkRe     = regexp.MustCompile(`(?is)<a\b[^>]*class=["'][^"']*\btr-dl\b[^"']*["'][^>]*>(.*?)</a>`)
	uTagRe         = regexp.MustCompile(`(?is)<u[^>]*>(.*?)</u>`)
	seedRe         = regexp.MustCompile(`(?is)seedmed[^>]*>\s*(?:<b>)?\s*([0-9]+)`)
	leechRe        = regexp.MustCompile(`(?is)leechmed[^>]*>\s*(?:<b>)?\s*([0-9]+)`)
	tagRe          = regexp.MustCompile(`(?s)<[^>]+>`)
	serialHintRe   = regexp.MustCompile(`(?i)(\[S[0-9]|Сезон|Серии|\bS[0-9]{1,2}E[0-9]{1,2}\b)`)
	yearRe         = regexp.MustCompile(`[\(\[,](\d{4})[,\)\]]`)
	titleSerial3Re = regexp.MustCompile(`^([^/\[\(]+) / [^/\[\(]+ / ([^/\[\(]+) \[S[0-9]`)
	titleSerial2Re = regexp.MustCompile(`^([^/\[\(]+) / ([^/\[\(]+) \[S[0-9]`)
	titleSerial1Re = regexp.MustCompile(`^([^/\[\(]+) \[S[0-9]`)
	titleMovie3Re  = regexp.MustCompile(`^([^/\(]+) / [^/\(]+ / ([^/\(]+) \(`)
	titleMovie2Re  = regexp.MustCompile(`^([^/\(]+) / ([^/\(]+) \(`)
	titleMovie1Re  = regexp.MustCompile(`^([^/\(]+) \(`)
	titleSplitRe   = regexp.MustCompile(`(\[|/|\(|\|)`)
	sizeRestRe     = regexp.MustCompile(`^[0-9]+(?:[.,][0-9]+)?\s*[KMGTP]?i?B$`)
)

func stripTags(s string) string {
	s = tagRe.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	return strings.Join(strings.Fields(s), " ")
}

func hasClassToken(classes, want string) bool {
	for _, c := range strings.Fields(classes) {
		if c == want {
			return true
		}
	}
	return false
}

// extractCategory supports both old TorrentPier URLs (tracker.php?f=5) and
// the newer XenForo-like routes used by UzTracker (/forums/slug.5). The
// category anchor is a.gen in both variants.
func extractCategory(row string) string {
	for _, tag := range anchorTagRe.FindAllString(row, -1) {
		cm := classAttrRe.FindStringSubmatch(tag)
		if len(cm) < 2 || !hasClassToken(cm[1], "gen") {
			continue
		}
		hm := hrefAttrRe.FindStringSubmatch(tag)
		if len(hm) < 2 {
			continue
		}
		if id := categoryIDFromHref(hm[1]); id != "" {
			return id
		}
	}
	if id := categoryIDFromHref(row); id != "" {
		return id
	}
	if m := categoryRe.FindStringSubmatch(row); len(m) > 1 {
		return m[1]
	}
	return ""
}

func categoryIDFromHref(raw string) string {
	if m := categoryRe.FindStringSubmatch(raw); len(m) > 1 {
		return m[1]
	}
	if m := forumPathRe.FindStringSubmatch(raw); len(m) > 1 {
		return m[1]
	}
	return ""
}

func extractTopicID(rawURL string) string {
	if m := topicIDRe.FindStringSubmatch(rawURL); len(m) > 1 {
		return m[1]
	}
	path := rawURL
	if u, err := url.Parse(rawURL); err == nil && u.Path != "" {
		path = u.Path
	}
	if m := threadIDRe.FindStringSubmatch(path); len(m) > 1 {
		return m[1]
	}
	return ""
}

// extractSize handles both <td><u>4.5 GB</u></td> and the newer UzTracker
// cell with raw bytes in <u> and the human size in a.tr-dl.
func extractSize(cell string) string {
	if m := sizeLinkRe.FindStringSubmatch(cell); len(m) > 1 {
		if s := stripTags(m[1]); s != "" {
			return s
		}
	}
	if m := uTagRe.FindStringSubmatch(cell); len(m) > 1 {
		if s := stripTags(m[1]); s != "" && !isDigits(s) {
			return s
		}
	}
	s := stripTags(cell)
	fields := strings.Fields(s)
	if len(fields) >= 2 && isDigits(fields[0]) {
		rest := strings.Join(fields[1:], " ")
		if m := sizeRestRe.FindString(rest); m != "" {
			return m
		}
	}
	return s
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func resolveURL(host, href string) string {
	href = strings.TrimSpace(html.UnescapeString(href))
	if strings.HasPrefix(href, "http://") || strings.HasPrefix(href, "https://") {
		return href
	}
	base, err := url.Parse(host + "/")
	if err != nil {
		return strings.TrimRight(host, "/") + "/" + strings.TrimLeft(href, "./")
	}
	ref, err := url.Parse(href)
	if err != nil {
		return href
	}
	return base.ResolveReference(ref).String()
}

func parseTitle(title string) (string, string, int) {
	year := 0
	if m := yearRe.FindStringSubmatch(title); len(m) > 1 {
		year, _ = strconv.Atoi(m[1])
	}
	for _, m := range [][]string{titleSerial3Re.FindStringSubmatch(title), titleSerial2Re.FindStringSubmatch(title)} {
		if len(m) == 3 {
			return strings.TrimSpace(m[1]), strings.TrimSpace(m[2]), year
		}
	}
	if m := titleSerial1Re.FindStringSubmatch(title); len(m) == 2 {
		return strings.TrimSpace(m[1]), "", year
	}
	if m := titleMovie3Re.FindStringSubmatch(title); len(m) == 3 {
		return strings.TrimSpace(m[1]), strings.TrimSpace(m[2]), year
	}
	if m := titleMovie2Re.FindStringSubmatch(title); len(m) == 3 {
		return strings.TrimSpace(m[1]), strings.TrimSpace(m[2]), year
	}
	if m := titleMovie1Re.FindStringSubmatch(title); len(m) == 2 {
		return strings.TrimSpace(m[1]), "", year
	}
	return "", "", year
}

func firstTokenTitle(title string) string {
	return strings.TrimSpace(titleSplitRe.Split(title, 2)[0])
}

func parseDate(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 {
		if n > 1_000_000_000_000 {
			n /= 1000
		}
		return time.Unix(n, 0).UTC()
	}
	for _, layout := range []string{"02.01.2006 15:04", "2006-01-02 15:04", "02.01.2006", "2006-01-02"} {
		if tm, err := time.ParseInLocation(layout, raw, time.Local); err == nil {
			return tm.UTC()
		}
	}
	return time.Time{}
}

func parseRows(body, host string, typesFn func(string) []string) []storage.TorrentDetails {
	rows := rowRe.FindAllString(body, -1)
	out := make([]storage.TorrentDetails, 0, len(rows))
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, row := range rows {
		// Row title: TorrentPier puts the topic anchor first; choose the longest
		// text among matching anchors, because action links can repeat the href.
		title := ""
		for _, m := range titleAnchorRe.FindAllStringSubmatch(row, -1) {
			if t := strings.TrimSpace(stripTags(m[1])); len(t) > len(title) {
				title = t
			}
		}
		if title == "" {
			continue
		}
		dm := detailsRe.FindStringSubmatch(row)
		if len(dm) < 2 {
			continue
		}
		detailsURL := resolveURL(host, dm[1])
		if extractTopicID(detailsURL) == "" {
			continue
		}
		cat := extractCategory(row)
		types := typesFn(cat)
		if len(types) == 0 && cat == "" {
			if serialHintRe.MatchString(title) {
				types = []string{"serial"}
			} else {
				types = []string{"movie"}
			}
		}
		if len(types) == 0 {
			continue
		}
		cells := cellRe.FindAllStringSubmatch(row, -1)
		sizeName := ""
		if len(cells) > 5 {
			sizeName = extractSize(cells[5][1])
		}
		if sizeName == "" {
			continue
		}
		seedRaw := ""
		if m := seedRe.FindStringSubmatch(row); len(m) > 1 {
			seedRaw = m[1]
		}
		leechRaw := ""
		if m := leechRe.FindStringSubmatch(row); len(m) > 1 {
			leechRaw = m[1]
		}
		dateRaw := ""
		if len(cells) > 0 {
			last := cells[len(cells)-1][1]
			if m := uTagRe.FindStringSubmatch(last); len(m) > 1 {
				dateRaw = stripTags(m[1])
			} else {
				dateRaw = stripTags(last)
			}
		}
		created := parseDate(dateRaw)
		if created.IsZero() {
			created = time.Now().UTC()
		}
		magnet := ""
		if m := magnetRe.FindStringSubmatch(row); len(m) > 1 {
			magnet = html.UnescapeString(m[1])
		}
		download := ""
		if m := downloadRe.FindStringSubmatch(row); len(m) > 1 {
			download = resolveURL(host, m[1])
		}
		name, original, relased := parseTitle(title)
		if strings.TrimSpace(name) == "" {
			name = firstTokenTitle(title)
		}
		if strings.TrimSpace(name) == "" {
			continue
		}
		sid, _ := strconv.Atoi(seedRaw)
		pir, _ := strconv.Atoi(leechRaw)
		rec := storage.TorrentRecord{
			TrackerName:  "",
			Types:        types,
			URL:          detailsURL,
			Title:        title,
			Sid:          sid,
			Pir:          pir,
			SizeName:     sizeName,
			CreateTime:   created.Format(time.RFC3339Nano),
			UpdateTime:   now,
			Name:         name,
			OriginalName: original,
			Relased:      relased,
			Magnet:       magnet,
			SearchName:   core.SearchName(name),
			SearchOrig:   core.SearchName(firstNonEmpty(original, name)),
		}.ToMap()
		if download != "" {
			rec["_dl"] = download
		}
		out = append(out, rec)
	}
	return out
}

// magnetNeedsTorrentDownload сообщает, что magnet из разметки трекера
// испорчен и info-hash надо брать из .torrent. UzTracker иногда отдаёт в
// magnet-ссылке сырые байты info-hash, прогнанные через UTF-8 с заменой
// невалидных последовательностей на U+FFFD (EF BF BD): такая строка всё ещё
// выглядит как 40 hex-символов, но хэш неверный и TorrServer не может найти
// пиров. Невалидный/неполный xt ловим тем же условием.
func magnetNeedsTorrentDownload(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	hexHash, _, _ := core.ParseMagnet(raw)
	if hexHash == "" {
		return strings.Contains(strings.ToLower(raw), "urn:btih:")
	}
	return strings.Contains(strings.ToLower(hexHash), "efbfbd")
}

func (p *Parser) resolveMagnet(ctx context.Context, item storage.TorrentDetails) bool {
	magnet := strings.TrimSpace(asString(item["magnet"]))
	dl := strings.TrimSpace(asString(item["_dl"]))
	delete(item, "_dl")
	if magnet != "" && !(dl != "" && magnetNeedsTorrentDownload(magnet)) {
		return true
	}
	if dl == "" {
		// Нет ни magnet, ни .torrent — либо magnet испорчен, а ссылки на
		// .torrent нет: сохранять строку с неверным info-hash нельзя.
		return false
	}
	if magnet != "" {
		log.Printf("%s: magnet hash is corrupted, fetching .torrent from %s", p.opts.Name, dl)
	}
	data, err := p.fetchBytes(ctx, dl)
	if err != nil {
		log.Printf("%s: download magnet failed url=%s: %v", p.opts.Name, dl, err)
		return false
	}
	magnet, err = core.TorrentBytesToMagnetErr(data)
	if err != nil || strings.TrimSpace(magnet) == "" {
		log.Printf("%s: torrent from %s did not yield a magnet: %v", p.opts.Name, dl, err)
		return false
	}
	item["magnet"] = magnet
	return true
}

func (p *Parser) saveTorrents(ctx context.Context, items []storage.TorrentDetails) (int, int, int, int, error) {
	added, updated, skipped, failed := 0, 0, 0, 0
	plog := core.NewParserLog(p.opts.Name, filepath.Join(p.DB.DataDirPath(), "log"), p.config().LogParsers && p.settings().Log)
	bucketCache := make(map[string]map[string]storage.TorrentDetails, len(items))
	changed := make(map[string]time.Time, len(items))
	for _, incoming := range items {
		select {
		case <-ctx.Done():
			return added, updated, skipped, failed, ctx.Err()
		default:
		}
		if !p.resolveMagnet(ctx, incoming) {
			failed++
			continue
		}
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
		if !exists {
			if oldURL, found := storage.FindByTrackerID(bucket, p.opts.Name, urlv); found {
				existing = bucket[oldURL]
				delete(bucket, oldURL)
				exists = true
			}
		}
		var ex storage.TorrentDetails
		if exists {
			ex = existing
		}
		merged := storage.MergeTorrent(ex, incoming, p.config().TracksAttempt)
		if !merged.Changed {
			skipped++
			continue
		}
		bucket[urlv] = merged.Torrent
		changed[key] = recordTime(merged.Torrent)
		if !merged.IsNew {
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
	return added, updated, skipped, failed, p.requestGate.Err(p.opts.Name)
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

	res := ParseResult{Status: "ok", PerCategory: map[string]int{}}
	if isDisabled(p.config().DisableTrackers, p.opts.Name) {
		return ParseResult{Status: "disabled"}, nil
	}
	if p.host() == "" {
		return ParseResult{Status: "config missing"}, nil
	}
	body, err := p.fetchPage(ctx, p.searchURL("", page))
	if err != nil {
		if errors.Is(err, core.ErrNotAuthorized) {
			res.Status = core.StatusWorkLogin
		}
		return res, err
	}
	items := parseRows(body, p.host(), p.opts.Types)
	for i := range items {
		items[i]["trackerName"] = p.opts.Name
	}
	res.Fetched = len(items)
	if len(items) == 0 {
		log.Printf("%s: page %d parsed 0 rows", p.opts.Name, page)
		return res, nil
	}
	a, u, s, f, err := p.saveTorrents(ctx, items)
	res.Added, res.Updated, res.Skipped, res.Failed = a, u, s, f
	if err != nil {
		return res, err
	}
	log.Printf("%s: page %d fetched=%d added=%d updated=%d skipped=%d failed=%d", p.opts.Name, page, res.Fetched, a, u, s, f)
	return res, nil
}

// QuickSearch answers a Lampa query from one search page. The first result
// page is capped and missing magnets are fetched through the authenticated
// download endpoint before saving.
func (p *Parser) QuickSearch(ctx context.Context, query string) (int, error) {
	return p.QuickSearchHinted(ctx, query, search.LiveSearchHint{})
}

// QuickSearchHinted is QuickSearch with the client's card filters.
func (p *Parser) QuickSearchHinted(ctx context.Context, query string, hint search.LiveSearchHint) (int, error) {
	if isDisabled(p.config().DisableTrackers, p.opts.Name) {
		return 0, nil
	}
	if p.host() == "" {
		return 0, fmt.Errorf("%s: host is not configured", p.opts.Name)
	}
	body, err := p.fetchPage(ctx, p.searchURL(query, 0))
	if err != nil {
		return 0, err
	}
	items := parseRows(body, p.host(), p.opts.Types)
	for i := range items {
		items[i]["trackerName"] = p.opts.Name
	}
	rawRows := len(items)
	items = search.SelectLiveCandidates(items, liveSearchRows, query, hint)
	if len(items) == 0 {
		log.Printf("%s: quicksearch query=%q parsed %d rows, 0 relevant", p.opts.Name, query, rawRows)
		return 0, nil
	}
	added, updated, skipped, failed, err := p.saveTorrents(ctx, items)
	if err != nil {
		return added + updated, err
	}
	if added+updated == 0 {
		log.Printf("%s: quicksearch query=%q rows=%d added=%d updated=%d skipped=%d failed=%d", p.opts.Name, query, len(items), added, updated, skipped, failed)
	}
	return added + updated, nil
}

func asString(v any) string { return convert.String(v) }
func asInt(v any) int       { return convert.Int(v) }

func recordTime(t storage.TorrentDetails) time.Time {
	for _, key := range []string{"updateTime", "createTime"} {
		s := strings.TrimSpace(asString(t[key]))
		if s == "" {
			continue
		}
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
			if tm, err := time.Parse(layout, s); err == nil {
				return tm.UTC()
			}
		}
	}
	return time.Now().UTC()
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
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
