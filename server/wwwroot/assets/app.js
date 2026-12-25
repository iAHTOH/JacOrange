/*
 * Shared shell for the JacOrange pages: one theme mechanism and one navigation.
 *
 * Loaded with `defer` from index.html, stats.html and settings.html. The
 * anti-flash part is NOT here — it has to run before the first paint, so each
 * page keeps an identical inline snippet in <head>; see themeBootSnippet below
 * for the text it must match.
 */
(function () {
  'use strict';

  var THEME_KEY = 'theme';

  /* ------------------------------------------------------------- theme --
   * The pages already agreed on Tailwind's `class` strategy (a `dark` class on
   * <html>), so every existing dark: utility keeps working untouched. What they
   * did not agree on was reading the stored choice back: stats and settings had
   * the boot snippet, index.html did not, so a theme picked on one page was
   * ignored by the other two until the browser was restarted.
   */
  function prefersDark() {
    return window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches;
  }

  function stored() {
    try {
      return localStorage.getItem(THEME_KEY);
    } catch (e) {
      // Private mode, or site data blocked. Fall back to the system setting.
      return null;
    }
  }

  function isDark() {
    return document.documentElement.classList.contains('dark');
  }

  function apply(dark) {
    document.documentElement.classList.toggle('dark', dark);
    var meta = document.querySelector('meta[name="theme-color"]');
    if (meta) meta.setAttribute('content', dark ? '#0d0503' : '#f9fafb');
    document.querySelectorAll('[data-theme-icon="moon"]').forEach(function (el) {
      el.classList.toggle('hidden', !dark);
    });
    document.querySelectorAll('[data-theme-icon="sun"]').forEach(function (el) {
      el.classList.toggle('hidden', dark);
    });
  }

  function toggleTheme() {
    var dark = !isDark();
    apply(dark);
    try {
      localStorage.setItem(THEME_KEY, dark ? 'dark' : 'light');
    } catch (e) {
      // Nothing to do — the choice just will not survive the reload.
    }
  }

  /* -------------------------------------------------------------- rail --
   * The desktop panel is a rail: 68px of icons, widened to 236px by the toggle
   * in its top corner. The class lives on <html> and is restored before first
   * paint by the inline snippet in each page's <head> (the same one that picks
   * the theme), so a page never paints the wrong width and then jumps.
   */
  var NAV_KEY = 'nav';

  function navOpen() {
    return document.documentElement.classList.contains('nav-open');
  }

  function applyNav(open) {
    document.documentElement.classList.toggle('nav-open', open);
    var btn = document.querySelector('#appHeader [data-action="toggle-nav"]');
    if (!btn) return;
    var label = open ? 'Свернуть меню' : 'Развернуть меню';
    btn.setAttribute('aria-expanded', open ? 'true' : 'false');
    btn.setAttribute('aria-label', label);
    btn.setAttribute('title', label);
  }

  function toggleNav() {
    var open = !navOpen();
    applyNav(open);
    try {
      localStorage.setItem(NAV_KEY, open ? 'expanded' : 'collapsed');
    } catch (e) {
      // Nothing to do — the choice just will not survive the reload.
    }
  }

  /* ------------------------------------------------------------- shell --
   * One definition of the navigation, rendered into
   * <header id="appHeader" data-page="..."> on every page. It is a side panel on
   * a desktop and a bottom bar on a phone — the same DOM either way, restyled by
   * a media query, so a page never has to know which shape it is in.
   *
   * Before this, index linked to /stats and /settings while both of those linked
   * only back to "/", so there was no route from statistics to settings without
   * passing through the search page.
   */
  var ICON = {
    search: '<circle cx="11" cy="11" r="7"></circle><path d="M20 20l-3.5-3.5"></path>',
    trackers: '<rect x="3" y="4" width="18" height="7" rx="2"></rect><rect x="3" y="14" width="18" height="7" rx="2"></rect><path d="M7 7.5h.01M7 17.5h.01"></path>',
    stats: '<path d="M4 20V10M10 20V4M16 20v-7M22 20H2"></path>',
    schedule: '<circle cx="12" cy="13" r="8"></circle><path d="M12 9v4l2.5 1.5M9 2h6"></path>',
    docs: '<path d="M4 5a2 2 0 012-2h13v18H6a2 2 0 01-2-2z"></path><path d="M8 7h7M8 11h5"></path>',
    panel: '<rect x="3" y="4" width="18" height="16" rx="2"></rect><path d="M9 4v16"></path>',
    logout: '<path d="M9 21H5a2 2 0 01-2-2V5a2 2 0 012-2h4"></path><path d="M16 17l5-5-5-5M21 12H9"></path>',
    settings: '<circle cx="12" cy="12" r="3"></circle><path d="M19.4 15a1.7 1.7 0 00.3 1.9l.1.1a2 2 0 11-2.8 2.8l-.1-.1a1.7 1.7 0 00-1.9-.3 1.7 1.7 0 00-1 1.5V21a2 2 0 11-4 0v-.1A1.7 1.7 0 008 19.4a1.7 1.7 0 00-1.9.3l-.1.1a2 2 0 11-2.8-2.8l.1-.1a1.7 1.7 0 00.3-1.9 1.7 1.7 0 00-1.5-1H2a2 2 0 110-4h.1A1.7 1.7 0 004.6 8a1.7 1.7 0 00-.3-1.9l-.1-.1a2 2 0 112.8-2.8l.1.1a1.7 1.7 0 001.9.3H9a1.7 1.7 0 001-1.5V2a2 2 0 114 0v.1a1.7 1.7 0 001 1.5 1.7 1.7 0 001.9-.3l.1-.1a2 2 0 112.8 2.8l-.1.1a1.7 1.7 0 00-.3 1.9V9a1.7 1.7 0 001.5 1H22a2 2 0 110 4h-.1a1.7 1.7 0 00-1.5 1z"></path>'
  };

  var NAV = [
    { group: 'Работа' },
    { id: 'search', href: '/', label: 'Поиск' },
    { id: 'trackers', href: '/trackers', label: 'Трекеры', badge: true },
    { id: 'stats', href: '/stats', label: 'Статистика' },
    { group: 'Система' },
    { id: 'schedule', href: '/schedule', label: 'Расписание' },
    { id: 'settings', href: '/settings', label: 'Настройки' },
    { id: 'docs', href: '/docs', label: 'Документация' },
    // «Выход» — не страница, а действие сеанса: он существует только когда
    // панель закрыта входом, поэтому пункт рисуется скрытым, а показывает его
    // fillStatus() по ответу /auth/status. Скрыт инлайновым стилем, а не
    // классом: `.app-nav a { display: flex }` специфичнее, чем `.hidden`.
    { id: 'logout', href: '/logout', label: 'Выход', hidden: true }
  ];

  function svg(path, size) {
    return '<svg width="' + size + '" height="' + size + '" viewBox="0 0 24 24" fill="none" ' +
      'stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" ' +
      'aria-hidden="true">' + path + '</svg>';
  }

  var BRAND_ICON = svg('<circle cx="12" cy="12" r="3"></circle>' +
    '<path d="M12 2v3M12 19v3M2 12h3M19 12h3M4.9 4.9l2.1 2.1M17 17l2.1 2.1M19.1 4.9L17 7M7 17l-2.1 2.1"></path>', 21);

  var MOON_ICON = '<svg data-theme-icon="moon" width="17" height="17" viewBox="0 0 24 24" fill="none" ' +
    'stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">' +
    '<path d="M21 12.8A9 9 0 1111.2 3a7 7 0 009.8 9.8z"></path></svg>';

  var SUN_ICON = '<svg data-theme-icon="sun" width="17" height="17" viewBox="0 0 24 24" fill="none" ' +
    'stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">' +
    '<circle cx="12" cy="12" r="4"></circle>' +
    '<path d="M12 2v2M12 20v2M2 12h2M20 12h2M4.9 4.9l1.4 1.4M17.7 17.7l1.4 1.4M19.1 4.9l-1.4 1.4M6.3 17.7l-1.4 1.4"></path></svg>';

  function navHTML(page) {
    return NAV.map(function (item) {
      if (item.group) return '<div class="app-nav-title">' + item.group + '</div>';
      var current = item.id === page ? ' aria-current="page"' : '';
      var badge = item.badge ? '<span class="app-badge" data-attention hidden></span>' : '';
      var shown = item.hidden ? ' style="display:none"' : '';
      return '<a href="' + item.href + '"' + current + ' title="' + item.label + '"' + shown + '>' +
        svg(ICON[item.id], 18) +
        '<span class="app-nav-label">' + item.label + '</span>' + badge + '</a>';
    }).join('');
  }

  function renderHeader() {
    var host = document.getElementById('appHeader');
    if (!host) return;

    host.innerHTML =
      '<div class="app-shell">' +
        '<div class="app-top">' +
          '<a class="app-brand" href="/" aria-label="JacOrange — на главную">' +
            '<span class="app-brand-mark">' + BRAND_ICON + '</span>' +
            '<span class="app-brand-text">' +
              '<span class="app-brand-name">JacOrange</span>' +
              '<span class="app-brand-version" data-version></span>' +
            '</span>' +
          '</a>' +
          '<button type="button" class="app-icon-btn app-nav-toggle" data-action="toggle-nav" ' +
            'aria-controls="appNav" aria-expanded="false" aria-label="Развернуть меню" ' +
            'title="Развернуть меню">' + svg(ICON.panel, 18) + '</button>' +
        '</div>' +
        '<nav class="app-nav" id="appNav" aria-label="Разделы">' + navHTML(host.getAttribute('data-page') || '') + '</nav>' +
        '<div class="app-spacer"></div>' +
        '<div class="app-foot">' +
          '<span class="app-dot" data-health></span>' +
          '<span class="app-foot-text">' +
            '<span class="app-foot-line" data-health-text>Проверка…</span>' +
            '<span class="app-foot-sub" data-lastdb></span>' +
          '</span>' +
          '<button type="button" class="app-icon-btn" data-action="toggle-theme" ' +
            'aria-label="Сменить тему" title="Сменить тему">' + MOON_ICON + SUN_ICON + '</button>' +
        '</div>' +
      '</div>';

    document.documentElement.classList.add('has-shell');

    host.addEventListener('click', function (ev) {
      if (ev.target.closest('[data-action="toggle-theme"]')) toggleTheme();
      if (ev.target.closest('[data-action="toggle-nav"]')) toggleNav();
    });

    // The class was already restored before first paint; this only fills in the
    // button's label and aria-expanded to match.
    applyNav(navOpen());
  }

  /* Everything below is best-effort: the shell must render and navigate whether
   * or not these answer, so each failure is swallowed and simply leaves its slot
   * as it was. */
  function fillOne(url, apply) {
    fetch(url, { headers: { Accept: 'application/json' } })
      .then(function (r) { return r.ok ? r.json() : Promise.reject(r.status); })
      .then(apply)
      .catch(function () { });
  }

  function set(sel, text) {
    var el = document.querySelector('#appHeader [' + sel + ']');
    if (el) el.textContent = text;
  }

  function fillStatus() {
    fillOne('/version', function (d) { set('data-version', d.version || ''); });
    fillOne('/lastupdatedb', function (d) {
      if (d.lastupdatedb) set('data-lastdb', 'база: ' + d.lastupdatedb);
    });
    fillOne('/health', function (d) {
      var ok = String(d.status || '').toUpperCase() === 'OK';
      var dot = document.querySelector('#appHeader [data-health]');
      if (dot) {
        dot.classList.toggle('app-dot--down', !ok);
        // In the collapsed rail the label next to the dot is out of the flow, so
        // the dot has to say what it means on its own.
        dot.title = ok ? 'Служба работает' : 'Служба не отвечает';
      }
      set('data-health-text', ok ? 'Служба работает' : 'Служба не отвечает');
    });
    // The one number worth carrying onto every page: how many parsers need a
    // human. Without it a dead tracker stays invisible until someone opens the
    // trackers page or the log.
    // «Выход» показывается только когда есть из чего выходить: при выключенном
    // входе сеанса нет, и пункт меню был бы кнопкой без действия. GET /logout
    // снимает cookie и уводит на форму входа — ссылки достаточно, без JS.
    fillOne('/auth/status', function (d) {
      var link = document.querySelector('#appHeader a[href="/logout"]');
      if (link && d.enabled && d.authenticated) link.style.display = '';
    });
    fillOne('/stats/parsers', function (d) {
      // The verdict is the server's (`t.health.attention`). This used to
      // re-derive it from the raw run, and it had already drifted from the
      // trackers page — it counted `failed > 0` while the page did not — and
      // neither knew that an authorisation failure older than the last
      // successful login is superseded. One decision, two renderers.
      var n = 0;
      (d.trackers || []).forEach(function (t) {
        if (t.health && t.health.attention) n++;
      });
      var badge = document.querySelector('#appHeader [data-attention]');
      if (!badge) return;
      badge.textContent = n;
      badge.hidden = n === 0;
      badge.title = n + ' трекер(ов) требуют внимания';
    });
  }

  function init() {
    renderHeader();
    apply(isDark());
    fillStatus();
  }

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', init);
  } else {
    init();
  }

  window.JacOrange = {
    toggleTheme: toggleTheme,
    isDark: isDark,
    prefersDark: prefersDark,
    storedTheme: stored,
    toggleNav: toggleNav,
    navOpen: navOpen
  };
})();
