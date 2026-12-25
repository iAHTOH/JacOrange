package server

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"jacorange/app"
	"jacorange/internal/teststore"
	"jacorange/tracks"
)

// newAuthServer собирает сервер в отдельном каталоге (туда пишутся init.yaml
// и .auth-key) — так тесты не трогают рабочий конфиг.
func newAuthServer(t *testing.T, cfg app.Config) (*Server, string) {
	t.Helper()
	dir := t.TempDir()
	t.Chdir(dir)
	db := teststore.New(cfg, filepath.Join(dir, "Data"))
	s := New(cfg, db, tracks.New(filepath.Join(dir, "Data")), "")
	return s, dir
}

// authTestHandler — middleware с настоящими обработчиками входа и заглушкой
// вместо остальных страниц: 200 значит «гейт пропустил».
func authTestHandler(s *Server) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/login", s.handleLogin)
	mux.HandleFunc("/logout", s.handleLogout)
	mux.HandleFunc("/auth/status", s.handleAuthStatus)
	mux.HandleFunc("/admin/auth/password", s.handleAuthPassword)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})
	return s.middleware(mux)
}

func doLogin(t *testing.T, h http.Handler, login, password, next string) *httptest.ResponseRecorder {
	t.Helper()
	form := url.Values{"login": {login}, "password": {password}, "next": {next}}
	req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func sessionCookie(rec *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == authCookieName && c.Value != "" {
			return c
		}
	}
	return nil
}

func getWithCookie(h http.Handler, path, accept string, cookie *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// Протокол Lampa, Torznab, health/version и статика входа не требуют;
// страницы и /admin/* — требуют.
func TestAuthPathClassification(t *testing.T) {
	public := []string{
		"/api/v1.0/torrents", "/api/v1.0/qualitys", "/api/v1.0/conf",
		"/api/v2.0/indexers/all/results", "/torznab/api",
		"/api/v1/indexer", "/api/v1/search",
		"/health", "/health/background-jobs", "/version", "/lastupdatedb",
		"/login", "/logout", "/assets/app.css", "/img/favicon.svg", "/manifest.json",
		"/sync/conf", "/sync/fdb", "/cron/rutor/parse",
	}
	for _, p := range public {
		if !authPublicPath(p) {
			t.Errorf("%s должен быть открыт без входа", p)
		}
	}
	protected := []string{
		"/", "/settings", "/stats", "/stats/db", "/stats/trackers", "/trackers",
		"/docs", "/schedule", "/admin/config", "/admin/tracker-settings",
		"/admin/update", "/admin/update/apply",
		"/admin/p2p/status", "/admin/backup", "/auth/status", "/api/v1.0/docs",
		"/api/v1.0/docs/torrents", "/unknown/path",
	}
	for _, p := range protected {
		if authPublicPath(p) {
			t.Errorf("%s не должен открываться без входа", p)
		}
	}
}

// Вход из docker-compose (JACORANGE_AUTH_*): панель просит логин,
// неверный пароль не пускает, верный — пускает, пароль из панели не меняется.
func TestAuthEnvLoginFlow(t *testing.T) {
	t.Setenv(app.AuthEnvUser, "admin")
	t.Setenv(app.AuthEnvPassword, "correct-horse")
	cfg := app.DefaultConfig()
	s, _ := newAuthServer(t, cfg)
	h := authTestHandler(s)

	// Страница: редирект на форму входа с запоминанием адреса.
	rec := getWithCookie(h, "/settings", "text/html", nil)
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/login?next=") {
		t.Fatalf("без входа /settings: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	// JSON-запрос: 401, без редиректа.
	if rec = getWithCookie(h, "/admin/config", "application/json", nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("без входа /admin/config: %d, ждали 401", rec.Code)
	}
	// Протокол Lampa открыт.
	if rec = getWithCookie(h, "/api/v1.0/torrents?search=x", "application/json", nil); rec.Code != http.StatusOK {
		t.Errorf("Lampa API без входа: %d, ждали 200", rec.Code)
	}

	// Неверный пароль.
	rec = doLogin(t, h, "admin", "wrong", "/settings")
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, "/login?err=1") {
		t.Errorf("неверный пароль: редирект %q", loc)
	}
	if sessionCookie(rec) != nil {
		t.Error("при неверном пароле cookie выдаваться не должна")
	}

	// Верный пароль.
	rec = doLogin(t, h, "admin", "correct-horse", "/settings")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/settings" {
		t.Fatalf("вход: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	cookie := sessionCookie(rec)
	if cookie == nil {
		t.Fatal("после входа нет cookie сессии")
	}
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode {
		t.Errorf("cookie: HttpOnly=%v SameSite=%v", cookie.HttpOnly, cookie.SameSite)
	}

	// С cookie пускает и страницу, и /admin/*.
	if rec = getWithCookie(h, "/settings", "text/html", cookie); rec.Code != http.StatusOK {
		t.Errorf("со входом /settings: %d", rec.Code)
	}
	if rec = getWithCookie(h, "/admin/config", "application/json", cookie); rec.Code != http.StatusOK {
		t.Errorf("со входом /admin/config: %d", rec.Code)
	}

	// Подделанная cookie не принимается. Последний символ подписи — hex, и в
	// одном случае из шестнадцати он уже равен нулю: тогда «подделка» совпала
	// бы с настоящей cookie и тест падал бы на 200 через раз.
	tamperedValue := cookie.Value[:len(cookie.Value)-1] + "0"
	if tamperedValue == cookie.Value {
		tamperedValue = cookie.Value[:len(cookie.Value)-1] + "1"
	}
	tampered := &http.Cookie{Name: authCookieName, Value: tamperedValue}
	if rec = getWithCookie(h, "/settings", "application/json", tampered); rec.Code != http.StatusUnauthorized {
		t.Errorf("подделанная cookie: %d, ждали 401", rec.Code)
	}

	// Пароль задан окружением — из панели не меняется.
	req := httptest.NewRequest(http.MethodPost, "/admin/auth/password", strings.NewReader(`{"current":"correct-horse","new":"another-pass-1"}`))
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "password_from_env") {
		t.Errorf("смена пароля при env: %d %s", rec.Code, rec.Body.String())
	}
}

// Пароль по умолчанию (admin/admin): вход проходит, но до смены пароля панель
// закрыта; смена пишет bcrypt-хеш в init.yaml и открывает панель.
func TestAuthDefaultPasswordRequiresChange(t *testing.T) {
	t.Setenv(app.AuthEnvUser, "")
	t.Setenv(app.AuthEnvPassword, "")
	cfg := app.DefaultConfig()
	cfg.Postgres.Enable = false
	s, dir := newAuthServer(t, cfg)
	h := authTestHandler(s)

	rec := doLogin(t, h, "admin", "admin", "/")
	if loc := rec.Header().Get("Location"); loc != "/login?change=1" {
		t.Fatalf("вход с паролем по умолчанию: редирект %q, ждали /login?change=1", loc)
	}
	cookie := sessionCookie(rec)
	if cookie == nil {
		t.Fatal("нет cookie после входа с паролем по умолчанию")
	}

	// Пока пароль не сменён — только форма смены.
	if rec = getWithCookie(h, "/settings", "text/html", cookie); rec.Code != http.StatusSeeOther ||
		rec.Header().Get("Location") != "/login?change=1" {
		t.Errorf("до смены пароля /settings: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if rec = getWithCookie(h, "/admin/config", "application/json", cookie); rec.Code != http.StatusForbidden {
		t.Errorf("до смены пароля /admin/config: %d, ждали 403", rec.Code)
	}

	// Слишком короткий пароль отклоняется.
	postPass := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/admin/auth/password", strings.NewReader(body))
		req.AddCookie(cookie)
		r := httptest.NewRecorder()
		h.ServeHTTP(r, req)
		return r
	}
	if rec = postPass(`{"current":"admin","new":"short"}`); rec.Code != http.StatusBadRequest ||
		!strings.Contains(rec.Body.String(), "password_too_short") {
		t.Errorf("короткий пароль: %d %s", rec.Code, rec.Body.String())
	}
	if rec = postPass(`{"current":"admin","new":"admin"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("пароль-по-умолчанию принят: %d %s", rec.Code, rec.Body.String())
	}

	// Хороший пароль: 200, новая cookie, хеш в init.yaml.
	rec = postPass(`{"current":"admin","new":"NeW-pass-2026"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("смена пароля: %d %s", rec.Code, rec.Body.String())
	}
	newCookie := sessionCookie(rec)
	if newCookie == nil {
		t.Fatal("после смены пароля не выдана новая cookie")
	}
	yamlBytes, err := os.ReadFile(filepath.Join(dir, "init.yaml"))
	if err != nil {
		t.Fatalf("init.yaml не записан: %v", err)
	}
	var hash string
	for _, line := range strings.Split(string(yamlBytes), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "password_hash:") {
			hash = strings.Trim(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "password_hash:")), `"'`)
		}
	}
	if hash == "" {
		t.Fatalf("в init.yaml нет password_hash:\n%s", yamlBytes)
	}
	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte("NeW-pass-2026")); err != nil {
		t.Errorf("хеш в init.yaml не подходит к новому паролю: %v", err)
	}

	// Панель открыта новой cookie, старая больше не действует.
	if rec = getWithCookie(h, "/settings", "text/html", newCookie); rec.Code != http.StatusOK {
		t.Errorf("после смены пароля /settings: %d", rec.Code)
	}
	if rec = getWithCookie(h, "/admin/config", "application/json", cookie); rec.Code != http.StatusUnauthorized {
		t.Errorf("старая cookie после смены пароля: %d, ждали 401", rec.Code)
	}

	// И новый пароль работает для входа.
	rec = doLogin(t, h, "admin", "NeW-pass-2026", "/")
	if rec.Header().Get("Location") != "/" {
		t.Errorf("вход с новым паролем: редирект %q", rec.Header().Get("Location"))
	}
}

// Cookie с истёкшим сроком не принимается, даже если подпись верна.
func TestAuthSessionExpires(t *testing.T) {
	t.Setenv(app.AuthEnvUser, "admin")
	t.Setenv(app.AuthEnvPassword, "correct-horse")
	cfg := app.DefaultConfig()
	s, _ := newAuthServer(t, cfg)
	cred := s.authCredsNow()

	expired := time.Now().Add(-time.Hour).Unix()
	payload := cred.Login + "|" + itoa(expired) + "|" + cred.tag
	cookie := &http.Cookie{Name: authCookieName, Value: payload + "|" + s.authSign(payload)}
	req := httptest.NewRequest(http.MethodGet, "/settings", nil)
	req.AddCookie(cookie)
	if s.authSessionValid(req) {
		t.Error("просроченная cookie принята")
	}

	fresh := s.authNewCookie(req, cred)
	req2 := httptest.NewRequest(http.MethodGet, "/settings", nil)
	req2.AddCookie(fresh)
	if !s.authSessionValid(req2) {
		t.Error("свежая cookie не принята")
	}
}

// Перебор пароля с одного адреса притормаживается.
func TestAuthBruteForceLock(t *testing.T) {
	t.Setenv(app.AuthEnvUser, "admin")
	t.Setenv(app.AuthEnvPassword, "correct-horse")
	cfg := app.DefaultConfig()
	s, _ := newAuthServer(t, cfg)
	h := authTestHandler(s)

	for i := 0; i < authFreeAttempts+1; i++ {
		doLogin(t, h, "admin", "wrong", "/")
	}
	rec := doLogin(t, h, "admin", "correct-horse", "/")
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, "/login?err=slow") {
		t.Errorf("после перебора вход не приторможен: %q", loc)
	}
	if sessionCookie(rec) != nil {
		t.Error("во время блокировки cookie выдана")
	}
	if wait := s.authLockRemaining("192.0.2.1"); wait <= 0 {
		t.Errorf("блокировка не выставлена: %v", wait)
	}
}

// next из формы входа не должен уводить на чужой хост.
func TestSanitizeNext(t *testing.T) {
	cases := map[string]string{
		"":                  "/",
		"/settings":         "/settings",
		"/stats/db?x=1":     "/stats/db?x=1",
		"//evil.example":    "/",
		"http://evil":       "/",
		"/\\evil":           "/",
		"/a\r\nSet-Cookie:": "/",
	}
	for in, want := range cases {
		if got := sanitizeNext(in); got != want {
			t.Errorf("sanitizeNext(%q) = %q, ждали %q", in, got, want)
		}
	}
}

// Пароль в init.yaml (после смены из панели) действует и после перезапуска,
// а окружение всё равно главнее.
func TestAuthConfigHashAndEnvPrecedence(t *testing.T) {
	hash, err := bcrypt.GenerateFromPassword([]byte("from-config-1"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(app.AuthEnvUser, "")
	t.Setenv(app.AuthEnvPassword, "")
	cfg := app.DefaultConfig()
	cfg.Auth.PasswordHash = string(hash)
	s, _ := newAuthServer(t, cfg)

	cred := s.authCredsNow()
	if cred.Source != authSourceConfig || cred.MustChg {
		t.Fatalf("источник=%q must_change=%v", cred.Source, cred.MustChg)
	}
	if !cred.check("from-config-1") || cred.check("from-config-2") {
		t.Error("проверка пароля из конфига неверна")
	}

	// Переменная окружения перекрывает хеш из конфига.
	t.Setenv(app.AuthEnvPassword, "from-env-1")
	cred = s.authCredsNow()
	if cred.Source != authSourceEnv || !cred.check("from-env-1") || cred.check("from-config-1") {
		t.Error("env должен быть главнее init.yaml")
	}
}

func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	neg := v < 0
	if neg {
		v = -v
	}
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

// apikey и вход работают вместе: форма входа и её статика открыты без ключа,
// Lampa API без ключа по-прежнему 401, а вошедшему администратору ключ не
// нужен вовсе.
func TestAuthWithAPIKeySet(t *testing.T) {
	t.Setenv(app.AuthEnvUser, "admin")
	t.Setenv(app.AuthEnvPassword, "correct-horse")
	cfg := app.DefaultConfig()
	cfg.APIKey = "api-key-123"
	s, _ := newAuthServer(t, cfg)
	h := authTestHandler(s)

	// Форма входа и её статика — без ключа.
	if rec := getWithCookie(h, "/login", "text/html", nil); rec.Code != http.StatusOK {
		t.Errorf("форма входа без apikey: %d", rec.Code)
	}
	if rec := getWithCookie(h, "/img/favicon.svg", "", nil); rec.Code != http.StatusOK {
		t.Errorf("иконка без apikey: %d", rec.Code)
	}
	// API без ключа — 401, как и раньше.
	if rec := getWithCookie(h, "/api/v1.0/torrents?search=x", "application/json", nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("API без apikey: %d, ждали 401", rec.Code)
	}
	// Вход без ключа проходит, и с сессией /admin/config открыт без apikey.
	rec := doLogin(t, h, "admin", "correct-horse", "/admin/config")
	cookie := sessionCookie(rec)
	if cookie == nil {
		t.Fatalf("вход без apikey не удался: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if rec = getWithCookie(h, "/admin/config", "application/json", cookie); rec.Code != http.StatusOK {
		t.Errorf("вошедшему /admin/config без apikey: %d, ждали 200", rec.Code)
	}
}

// Выключенный вход возвращает прежнее поведение: страницы открыты.
func TestAuthDisabledLeavesPanelOpen(t *testing.T) {
	cfg := app.DefaultConfig()
	cfg.Auth.Enable = false
	s, _ := newAuthServer(t, cfg)
	h := authTestHandler(s)
	if rec := getWithCookie(h, "/settings", "text/html", nil); rec.Code != http.StatusOK {
		t.Errorf("auth.enable=false: /settings отдал %d", rec.Code)
	}
}
