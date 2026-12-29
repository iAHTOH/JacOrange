package server

import (
	"encoding/xml"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"jacorange/app"
)

// pages are the documents served to a browser.
var pages = []string{"index.html", "stats.html", "settings.html", "trackers.html", "schedule.html", "docs.html"}

func readWWW(t *testing.T, name string) string {
	t.Helper()
	b, err := fs.ReadFile(staticFS(), name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(b)
}

// externalResourceRe matches a resource the browser would fetch from another
// host — not a plain hyperlink, which is what <a href> is.
var externalResourceRe = regexp.MustCompile(`(?i)<(?:script|link|img|iframe)\b[^>]*\b(?:src|href)\s*=\s*["']https?://[^"']+`)

// The admin UI of a self-hosted service has to render with no outbound network.
// The pages used to load Tailwind from cdn.tailwindcss.com (a compiler that
// rebuilt the stylesheet in the browser on every open), Inter from Google Fonts
// and Font Awesome from cdnjs — so on a box with no internet, or one where those
// hosts are blocked, the settings page came up as unstyled HTML while the rest of
// the binary worked fine.
func TestPagesLoadNoExternalResources(t *testing.T) {
	for _, p := range pages {
		body := readWWW(t, p)
		for _, m := range externalResourceRe.FindAllString(body, -1) {
			t.Errorf("%s loads an external resource: %s", p, strings.TrimSpace(m))
		}
	}
}

// The generated stylesheet and the shared script are what replaced them.
func TestPagesUseSharedAssets(t *testing.T) {
	for _, p := range pages {
		body := readWWW(t, p)
		for _, want := range []string{`href="./assets/app.css"`, `src="./assets/app.js"`} {
			if strings.Count(body, want) != 1 {
				t.Errorf("%s: expected exactly one %s", p, want)
			}
		}
	}
	for _, asset := range []string{
		"assets/app.css",
		"assets/app.js",
		"assets/fonts/inter-cyrillic.woff2",
		"assets/fonts/inter-latin.woff2",
	} {
		if _, err := fs.ReadFile(staticFS(), asset); err != nil {
			t.Errorf("%s is not embedded: %v", asset, err)
		}
	}
}

// Every page mounts the shared header, and each names itself so the right link
// is marked current. index used to link to /stats and /settings while both of
// those linked only back to "/", so there was no way from statistics to
// settings without passing through the search page.
func TestPagesMountSharedHeader(t *testing.T) {
	want := map[string]string{
		"index.html":    `id="appHeader" data-page="search"`,
		"stats.html":    `id="appHeader" data-page="stats"`,
		"settings.html": `id="appHeader" data-page="settings"`,
		"trackers.html": `id="appHeader" data-page="trackers"`,
		"schedule.html": `id="appHeader" data-page="schedule"`,
		"docs.html":     `id="appHeader" data-page="docs"`,
	}
	for p, marker := range want {
		if !strings.Contains(readWWW(t, p), marker) {
			t.Errorf("%s does not mount the shared header (%s)", p, marker)
		}
	}
}

// The snippet has to run before the first paint, so it cannot move into
// assets/app.js and is duplicated by necessity. index.html shipped without it
// and hardcoded class="dark" on <html>, so a theme chosen on the settings page
// was ignored there — this pins every page to one snippet, byte for byte.
// Checking only the marker line was not enough: the comment above it had already
// drifted on schedule.html ("three copies" vs "copies"), which is how a copy
// starts to diverge in behaviour next.
func TestThemeBootstrapIsIdenticalOnEveryPage(t *testing.T) {
	const marker = `document.documentElement.classList.toggle('dark', storedTheme === 'dark' || (storedTheme === null && prefersDark));`
	const open = "<script>\n    // Runs before first paint"
	const close = "})();\n  </script>"
	var first, firstPage string
	for _, p := range pages {
		body := readWWW(t, p)
		if strings.Count(body, marker) != 1 {
			t.Errorf("%s: theme bootstrap missing or duplicated", p)
		}
		if strings.Count(body, `classList.toggle('nav-open'`) != 1 {
			t.Errorf("%s: the sidebar state is not restored before first paint", p)
		}
		if strings.Contains(body, `<html lang="ru" class="dark">`) {
			t.Errorf("%s hardcodes the dark class, overriding the stored choice", p)
		}
		i := strings.Index(body, open)
		if i < 0 {
			t.Errorf("%s: bootstrap snippet not found", p)
			continue
		}
		j := strings.Index(body[i:], close)
		if j < 0 {
			t.Errorf("%s: bootstrap snippet is not closed", p)
			continue
		}
		block := body[i : i+j+len(close)]
		if first == "" {
			first, firstPage = block, p
		} else if block != first {
			t.Errorf("%s: bootstrap snippet differs from the one in %s", p, firstPage)
		}
	}
}

// A Tailwind class with no rule fails silently in the browser, and app.css is a
// build artefact that a markup change can leave stale. This is the cheap half of
// that check: the classes the shared header itself needs must be present.
func TestGeneratedStylesheetCoversTheSharedHeader(t *testing.T) {
	css := readWWW(t, "assets/app.css")
	for _, sel := range []string{
		".app-shell", ".app-brand-mark", ".app-nav", ".app-nav-label",
		".app-nav-title", ".app-badge", ".app-foot", ".app-icon-btn",
		".app-top", ".app-nav-toggle", ":root.nav-open",
		"#appHeader", "--surface-border", "@font-face",
		// settings.html defined these inline until trackers.html needed them too
		".field-input", ".field-label", ".checkbox-row",
	} {
		if !strings.Contains(css, sel) {
			t.Errorf("app.css is missing %s — rerun ./build_css.sh", sel)
		}
	}
}

// Every entry in the shared navigation must resolve to a page that exists,
// otherwise a link in the header 404s.
func TestNavigationTargetsExist(t *testing.T) {
	js := readWWW(t, "assets/app.js")
	routes := map[string]string{
		"'/'":         "index.html",
		"'/trackers'": "trackers.html",
		"'/schedule'": "schedule.html",
		"'/stats'":    "stats.html",
		"'/settings'": "settings.html",
		"'/docs'":     "docs.html",
	}
	for href, page := range routes {
		if !strings.Contains(js, "href: "+href) {
			t.Errorf("app.js navigation is missing %s", href)
		}
		if _, err := fs.ReadFile(staticFS(), page); err != nil {
			t.Errorf("%s is linked from the navigation but not embedded: %v", page, err)
		}
	}
}

// index.html has advertised <link rel="search" href="/opensearch.xml"> since the
// beginning while nothing served that path, so browsers silently found no search
// description. Anything the pages advertise must be routed.
func TestAdvertisedSearchDescriptionIsServed(t *testing.T) {
	body := readWWW(t, "index.html")
	m := regexp.MustCompile(`<link rel="search"[^>]*href="([^"]+)"`).FindStringSubmatch(body)
	if m == nil {
		t.Skip("index.html no longer advertises a search description")
	}
	srv := &Server{}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, m[1], nil)
	req.Host = "jacorange.local:9117"
	srv.handleOpenSearch(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("%s answered %d, not 200", m[1], rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "opensearchdescription") {
		t.Errorf("content type = %q", ct)
	}
	var doc struct {
		ShortName string `xml:"ShortName"`
		URL       struct {
			Template string `xml:"template,attr"`
		} `xml:"Url"`
	}
	if err := xml.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("document is not well-formed XML: %v", err)
	}
	if doc.ShortName == "" {
		t.Error("document has no ShortName")
	}
	// The template must be absolute and built from the host the client used —
	// a self-hosted instance has no canonical address.
	want := "http://jacorange.local:9117/?s={searchTerms}"
	if doc.URL.Template != want {
		t.Errorf("template = %q, want %q", doc.URL.Template, want)
	}
}

// Behind a reverse proxy r.Host and the missing TLS state describe the back end,
// so an unforwarded template would point somewhere the browser cannot reach.
func TestOpenSearchHonoursForwardedHeaders(t *testing.T) {
	srv := &Server{}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/opensearch.xml", nil)
	req.Host = "127.0.0.1:9117"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "jacorange.example.org")
	srv.handleOpenSearch(rec, req)

	if !strings.Contains(rec.Body.String(), `template="https://jacorange.example.org/?s={searchTerms}"`) {
		t.Errorf("forwarded host ignored:\n%s", rec.Body.String())
	}
}

// The Host header is attacker-controlled, so it must not be able to close the
// attribute it lands in.
func TestOpenSearchEscapesTheHost(t *testing.T) {
	srv := &Server{}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/opensearch.xml", nil)
	req.Header.Set("X-Forwarded-Host", `evil"/><script>x</script>`)
	srv.handleOpenSearch(rec, req)

	if strings.Contains(rec.Body.String(), "<script>") {
		t.Errorf("host injected markup:\n%s", rec.Body.String())
	}
	var v any
	if err := xml.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Errorf("hostile host produced malformed XML: %v", err)
	}
}

// The description points at /?s=…; the page has to act on that parameter, or the
// browser's search box lands on an idle form. The form searched in place and
// never wrote the query to the address bar either, so no URL described a result.
func TestSearchPageHonoursTheQueryParameter(t *testing.T) {
	body := readWWW(t, "index.html")
	for _, want := range []string{
		`searchParams.get('s')`,  // a URL query runs the search
		`u.searchParams.set('s'`, // and a search produces such a URL
	} {
		if !strings.Contains(body, want) {
			t.Errorf("index.html is missing %s — /?s=… would not work", want)
		}
	}
}

// The schedule page tells the reader to turn the scheduler on "в настройках"
// and links there. That promise was made before the control existed, so the
// only way to enable it was editing init.yaml by hand — the page pointed at a
// page that could not do what it said.
func TestSettingsExposesTheSchedulerControls(t *testing.T) {
	settings := readWWW(t, "settings.html")
	for _, want := range []string{`data-path="scheduler"`, `data-path="schedulerfile"`} {
		if strings.Count(settings, want) != 1 {
			t.Errorf("settings.html is missing exactly one %s", want)
		}
	}

	// And the link that makes the promise still resolves.
	schedule := readWWW(t, "schedule.html")
	if strings.Contains(schedule, `href="/settings"`) && !strings.Contains(settings, `data-path="scheduler"`) {
		t.Error("schedule.html sends the reader to /settings, which has no scheduler control")
	}

	// The settings page must also point back, or a reader who turns the
	// scheduler on has nowhere to go to write the rules.
	if !strings.Contains(settings, `href="/schedule"`) {
		t.Error("settings.html does not link to the page where the rules are edited")
	}
}

// Панель самообновления не должна застревать. Проверено на живом сценарии:
// релиз на GitHub появляется раньше, чем CI опубликует образ, helper в этом
// окне отрабатывает впустую (контейнер пересоздан на прежнем образе), версия не
// меняется — и старая панель вечно крутила опрос, оставляя «Обновить»
// недоступной до перезагрузки страницы, так что обновление проходило только со
// второго раза. Поэтому у панели обязаны быть: нормализация чужой фазы
// (ota.mine === false), отдельная ветка «операция закончилась, версия та же» и
// возврат кнопок в терминальных ветках.
func TestSettingsUpdatePanelDoesNotHang(t *testing.T) {
	settings := readWWW(t, "settings.html")
	for _, want := range []string{
		"function updPhase(js)",
		"if (ota.mine === false) return 'idle';",
		"async function updAfterNoChange(js)",
		"const phase = updPhase(js);",
		"updAfterNoChange(js);",
		// Вердикт по версии, а не по фазе: пересоздание могло ещё идти.
		"const r = await fetch('/version');",
		// Кнопки возвращаются и после отказа (в т.ч. «образа в реестре ещё нет»).
		"showToast('Обновление не удалось', 'error');",
	} {
		if !strings.Contains(settings, want) {
			t.Errorf("settings.html: пропал кусок панели обновления %q — она снова может застрять", want)
		}
	}
	// В ветке отказа renderUpdate вызывается повторно (уже с updApplying=false),
	// иначе «Обновить» остаётся недоступной до перезагрузки страницы.
	idx := strings.Index(settings, "showToast('Обновление не удалось', 'error');")
	if idx < 0 || !strings.Contains(settings[idx-400:idx], "renderUpdate(js);") {
		t.Error("после отказа панель должна перерисоваться с активными кнопками")
	}
}

// Настройки трекеров правятся не в /settings, а у самой строки трекера на
// /trackers: шестерёнка перед «Запустить» раскрывает карточку настроек этого
// парсера. Проверяем, что страница действительно умеет их читать и сохранять.
//
// Список трекеров при этом больше нигде не дублируется руками: имя секции
// конфига приходит в /stats/parsers (TrackerState.Settings), а полноту
// «каждая секция TrackerSettings достижима из строки» стережёт
// TestEveryTrackerRowHasASettingsSection в tracker_settings_test.go — прежняя
// рукописная копия ростера в settings.html уже один раз разъехалась с
// app.Config (rudub и subsplease нельзя было настроить из панели вообще).
func TestTrackersPageOwnsTrackerSettings(t *testing.T) {
	page := readWWW(t, "trackers.html")
	for _, want := range []string{
		// кнопка настроек есть в строке и стоит перед «Запустить»
		`data-settings="`,
		`data-run="`,
		// сервер отдаёт имя секции конфига, страница его не выдумывает
		`t.settings`,
		// панель раскрывается слайдером и переживает автообновление строк
		`tk-panel`,
		`tk-item--open`,
		`/admin/tracker-settings?name=`,
		// сохранение шлёт только секцию, а не весь конфиг
		`method: 'POST'`,
		`setPath(body, fd.k, v)`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("trackers.html: пропал кусок настроек трекера %q", want)
		}
	}
	if strings.Index(page, `data-settings="`) > strings.Index(page, `data-run="`) {
		t.Error("кнопка настроек должна стоять перед кнопкой «Запустить»")
	}
	// Автообновление не должно перерисовывать таблицу целиком: иначе открытая
	// панель настроек (и набранное в её полях) теряется каждые 30 секунд.
	if strings.Contains(page, "el.rows.innerHTML = list.length") {
		t.Error("строки трекеров снова перерисовываются целиком — панель настроек будет закрываться на автообновлении")
	}

	// Раздел «Трекеры» из /settings убран совсем — вместе с рукописным списком.
	settings := readWWW(t, "settings.html")
	for _, gone := range []string{`id="trackerContainer"`, `const TRACKERS`, `data-tr="`, `функция Tracker`, `<span>Трекеры</span>`} {
		if strings.Contains(settings, gone) {
			t.Errorf("settings.html: раздел трекеров должен был переехать на /trackers, а тут остался %q", gone)
		}
	}
}

// У каждого трекера на /trackers перед названием должна быть его иконка из
// локального набора img/ico (как в таблице /stats), с запасной заглушкой для
// трекеров без отдельного файла.
func TestTrackersPageShowsLocalTrackerIcons(t *testing.T) {
	page := readWWW(t, "trackers.html")
	for _, want := range []string{
		`trackerIconPath`,
		`./img/ico/`,
		`tracker-icon`,
		`tracker-icon--fallback`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("trackers.html: иконки трекеров потеряли %q", want)
		}
	}
}

// Every tracker the server can serve must have a bundled icon; pages must
// resolve merged names ("nnmclub, kinozal") to the first tracker's icon
// instead of requesting a nonexistent combined filename from the network.
func TestEveryTrackerHasLocalIcon(t *testing.T) {
	for _, def := range app.ParserDefs() {
		path := "img/ico/" + strings.ToLower(def.Name) + ".ico"
		if _, err := fs.Stat(staticFS(), path); err != nil {
			t.Errorf("нет локальной иконки %s для трекера %s: %v", path, def.Name, err)
		}
	}
	for _, page := range []string{"index.html", "stats.html", "trackers.html"} {
		body := readWWW(t, page)
		if !strings.Contains(body, "TRACKER_ICON") {
			t.Errorf("%s: нет таблицы/хелпера локальных иконок трекеров", page)
		}
	}
	if body := readWWW(t, "index.html"); !strings.Contains(body, "split(/[,\\s+]+/)") {
		t.Error("index.html: составное имя трекера не разбирается для выбора иконки")
	}
	if body := readWWW(t, "stats.html"); !strings.Contains(body, "split(/[,\\s+]+/)") {
		t.Error("stats.html: составное имя трекера не разбирается для выбора иконки")
	}
}

// Карточка БД показывает только сводку по базе; разбивка «По трекерам»
// дублировала таблицу статистики трекеров и была убрана.
func TestStatsDBPageHasNoPerTrackerBreakdown(t *testing.T) {
	body := readWWW(t, "stats.html")
	for _, gone := range []string{"По трекерам", "db.trackers", "trackersHtml"} {
		if strings.Contains(body, gone) {
			t.Errorf("stats.html: в карточке БД снова появился блок «По трекерам» (%q)", gone)
		}
	}
}

// Колонки таблицы статистики сортируются кликом по заголовку (и с клавиатуры
// через кнопку внутри th), с переключением направления и aria-sort.
func TestStatsTableHasClickableColumnSorting(t *testing.T) {
	body := readWWW(t, "stats.html")
	if got := strings.Count(body, `data-sort="`); got != 8 {
		t.Errorf("stats.html: сортируемых столбцов %d, ожидалось 8", got)
	}
	for _, want := range []string{
		`data-sort="name"`, `data-sort="lastnewtor"`, `data-sort="alltorrents"`,
		`aria-sort="ascending"`, `handleSortHeaderClick`, `sort-btn`, `sort-arrow`,
		`updateSortIndicators`, `compareSortItems`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("stats.html: сортировка по клику потеряла %q", want)
		}
	}
}

func TestSettingsListsEveryConfigurableTracker(t *testing.T) {
	// Секции трекеров теперь читает и сохраняет /trackers (см. выше), поэтому
	// список из settings.html ушёл; тест оставлен, чтобы поймать возврат
	// рукописной копии ростера в разметку настроек.
	if strings.Contains(readWWW(t, "settings.html"), "const TRACKERS") {
		t.Fatal("settings.html снова завёл свой список трекеров — источник правды один: /stats/parsers")
	}
}

// «Выход» в левом меню: пункт есть на каждой странице, но показывается только
// при включённом входе и живой сессии — при выключенном входе выходить не из
// чего. Гейт держится на /auth/status, а само действие — обычная ссылка
// GET /logout: она снимает cookie и уводит на форму входа.
func TestNavigationHasLogout(t *testing.T) {
	js := readWWW(t, "assets/app.js")
	for _, want := range []string{
		`href: '/logout'`,
		`label: 'Выход'`,
		`fillOne('/auth/status'`,
		`d.enabled && d.authenticated`,
		`querySelector('#appHeader a[href="/logout"]')`,
		// скрыт до ответа /auth/status, иначе пункт мелькает там, где входа нет
		`item.hidden ? ' style="display:none"'`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js: пункт «Выход» потерял %q", want)
		}
	}
	// Пункт обязан быть в меню, а не только в разметке иконки.
	m := regexp.MustCompile(`(?s)var NAV = \[(.*?)\];`).FindStringSubmatch(js)
	if m == nil {
		t.Fatal("app.js: не нашёлся список NAV")
	}
	if !strings.Contains(m[1], "'/logout'") {
		t.Error("app.js: «Выход» не добавлен в NAV — пункта в меню не будет")
	}
}
