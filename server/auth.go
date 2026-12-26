package server

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"jacorange/app"
)

// Учётная запись панели: одна, администратор.
//
// Откуда берутся логин и пароль (env главнее конфига):
//  1. JACORANGE_AUTH_USER / JACORANGE_AUTH_PASSWORD — их задают в docker
//     compose; пока переменная задана, пароль из панели не меняется (панель
//     так и пишет: «задан в compose»);
//  2. auth.login / auth.password_hash в init.yaml — сюда пишет смена пароля
//     из панели (bcrypt);
//  3. ничего не задано — admin / admin, и до смены пароля панель ничего,
//     кроме формы смены, не показывает.
//
// Закрыты входом страницы и /admin/*; API для Lampa, Torznab, /health,
// /version, /sync, /cron остаются как были (их прикрывают apikey и
// локальный доступ, см. isLocalOnlyPath).

const (
	authCookieName = "jacorange_session"
	// authSessionTTL — сколько живёт cookie после входа.
	authSessionTTL = 30 * 24 * time.Hour
	// authMinPasswordLen — минимальная длина нового пароля.
	authMinPasswordLen = 8
	// authKeyFileName — ключ подписи cookie, рядом с init.yaml.
	authKeyFileName = ".auth-key"
	// authMaxSkew — запас на расхождение часов при проверке срока.
	authMaxSkew = time.Minute

	// Порог и шаг блокировки перебора: после authFreeAttempts неудач с одного
	// адреса вход притормаживается.
	authFreeAttempts = 10
	authBaseLock     = 30 * time.Second
	authMaxLock      = 15 * time.Minute
)

// Источники пароля.
const (
	authSourceEnv     = "env"
	authSourceConfig  = "config"
	authSourceDefault = "default"
)

// authCreds — действующие учётные данные и признак «пароль по умолчанию».
type authCreds struct {
	Login   string
	Source  string
	MustChg bool
	// tag меняется вместе с паролем и логином: старые cookie перестают
	// действовать, как только пароль сменили.
	tag   string
	check func(string) bool
}

// authState — ключ подписи cookie и счётчики неудачных входов по адресам.
type authState struct {
	mu    sync.Mutex
	key   []byte
	fails map[string]*authFailures
}

type authFailures struct {
	count int
	until time.Time
}

// initAuth готовит ключ подписи сессий (файл рядом с init.yaml, 0600).
// Не удалось создать файл — ключ живёт только в памяти, сессии придётся
// завести заново после перезапуска; это не повод не запускать сервер.
func (s *Server) initAuth() {
	s.authOnce.Do(func() {
		st := &authState{fails: map[string]*authFailures{}}
		if key, err := readOrCreateAuthKey(authKeyFileName); err == nil {
			st.key = key
		} else {
			key := make([]byte, 32)
			_, _ = rand.Read(key)
			st.key = key
		}
		s.auth = st
	})
}

func readOrCreateAuthKey(path string) ([]byte, error) {
	if b, err := os.ReadFile(path); err == nil {
		if key, decErr := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b))); decErr == nil && len(key) == 32 {
			return key, nil
		}
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".auth-key-*")
	if err != nil {
		return nil, err
	}
	tmpPath := tmp.Name()
	_ = tmp.Chmod(0o600)
	if _, err := tmp.WriteString(base64.StdEncoding.EncodeToString(key)); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpPath)
		return nil, err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		os.Remove(tmpPath)
		return nil, err
	}
	return key, nil
}

// authCredsNow — действующие логин, источник пароля и проверка пароля.
func (s *Server) authCredsNow() authCreds {
	cfg := s.GetConfig().Auth
	login := strings.TrimSpace(cfg.Login)
	if v := strings.TrimSpace(os.Getenv(app.AuthEnvUser)); v != "" {
		login = v
	}
	if login == "" {
		login = app.AuthDefaultLogin
	}
	var (
		cred              authCreds
		secret            string
		mustChangeDefault bool
	)
	if envPass := os.Getenv(app.AuthEnvPassword); envPass != "" {
		pass := envPass
		cred.Source = authSourceEnv
		secret = pass
		cred.check = func(p string) bool {
			return subtle.ConstantTimeCompare([]byte(p), []byte(pass)) == 1
		}
		mustChangeDefault = login == app.AuthDefaultLogin && pass == app.AuthDefaultPasswd
	} else if hash := strings.TrimSpace(cfg.PasswordHash); hash != "" {
		cred.Source = authSourceConfig
		secret = hash
		cred.check = func(p string) bool {
			return bcrypt.CompareHashAndPassword([]byte(hash), []byte(p)) == nil
		}
	} else {
		cred.Source = authSourceDefault
		secret = app.AuthDefaultPasswd
		cred.check = func(p string) bool {
			return subtle.ConstantTimeCompare([]byte(p), []byte(app.AuthDefaultPasswd)) == 1
		}
		mustChangeDefault = true
	}
	cred.Login = login
	cred.MustChg = mustChangeDefault
	sum := sha256.Sum256([]byte("jacorange-auth-tag|" + login + "|" + secret))
	cred.tag = hex.EncodeToString(sum[:8])
	return cred
}

func (s *Server) authEnabled() bool {
	return s.GetConfig().Auth.Enable
}

// authPublicPath — пути, которым вход не нужен: протокол Lampa и Torznab,
// служебные /health и /version, синхронизация между инстансами, cron,
// статика (она нужна самой форме входа).
func authPublicPath(path string) bool {
	lp := strings.ToLower(path)
	if lp != "/" {
		lp = strings.TrimSuffix(lp, "/")
	}
	switch lp {
	case "/login", "/logout",
		"/health", "/health/background-jobs", "/version", "/lastupdatedb", "/opensearch.xml",
		"/api/v1.0/torrents", "/api/v1.0/qualitys", "/api/v1.0/conf",
		"/api/v1/indexer", "/api/v1/search", "/torznab/api",
		"/manifest.json", "/favicon.ico":
		return true
	}
	for _, prefix := range []string{
		"/api/v1/", "/api/v2.0/", "/torznab/", "/sync/", "/cron/", "/jsondb/",
		"/assets/", "/img/",
		// /dev/* и /debug/* пускает только middleware по локальному адресу,
		// логин для них не нужен — иначе локальные скрипты сломались бы.
		"/dev/", "/debug/",
	} {
		if strings.HasPrefix(lp, prefix) {
			return true
		}
	}
	return false
}

// authProtected сообщает, что путь требует входа.
func (s *Server) authProtected(path string) bool {
	return s.authEnabled() && !authPublicPath(path)
}

// authSign — подпись полезной нагрузки cookie.
func (s *Server) authSign(payload string) string {
	s.initAuth()
	s.auth.mu.Lock()
	key := s.auth.key
	s.auth.mu.Unlock()
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(payload))
	return hex.EncodeToString(mac.Sum(nil))
}

// authNewCookie собирает cookie сессии для текущих учётных данных.
func (s *Server) authNewCookie(r *http.Request, cred authCreds) *http.Cookie {
	exp := time.Now().Add(authSessionTTL).Unix()
	payload := fmt.Sprintf("%s|%d|%s", cred.Login, exp, cred.tag)
	value := payload + "|" + s.authSign(payload)
	return &http.Cookie{
		Name:     authCookieName,
		Value:    value,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.requestIsHTTPS(r),
		Expires:  time.Unix(exp, 0),
		MaxAge:   int(authSessionTTL / time.Second),
	}
}

// requestIsHTTPS — является ли запрос HTTPS. X-Forwarded-Proto принимается
// только от доверенного прокси (trusted_proxies); иначе заголовок может
// подделать любой клиент и, например, выставить Secure-cookie не тому.
func (s *Server) requestIsHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	peer := parseRemoteIP(r.RemoteAddr)
	if !s.isTrustedProxy(peer) {
		return false
	}
	proto := r.Header.Get("X-Forwarded-Proto")
	if parts := strings.Split(proto, ","); len(parts) > 0 {
		proto = parts[len(parts)-1]
	}
	return strings.EqualFold(strings.TrimSpace(proto), "https")
}

// requestIsHTTPS без конфига сервера forwarded-заголовкам не доверяет.
func requestIsHTTPS(r *http.Request) bool {
	return r != nil && r.TLS != nil
}

// authSessionValid проверяет cookie: подпись, срок, совпадение с текущими
// логином и паролем.
func (s *Server) authSessionValid(r *http.Request) bool {
	if r == nil {
		return false
	}
	c, err := r.Cookie(authCookieName)
	if err != nil || c == nil {
		return false
	}
	parts := strings.Split(c.Value, "|")
	if len(parts) != 4 {
		return false
	}
	payload := parts[0] + "|" + parts[1] + "|" + parts[2]
	if !hmac.Equal([]byte(parts[3]), []byte(s.authSign(payload))) {
		return false
	}
	exp, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || time.Now().After(time.Unix(exp, 0).Add(authMaxSkew)) {
		return false
	}
	cred := s.authCredsNow()
	return parts[0] == cred.Login && parts[2] == cred.tag
}

// isLocalOrAuthed — обработчикам /admin/*: локальный адрес (как раньше) или
// вошедший администратор. Так панель работает из интернета после входа и
// по-прежнему не требует пароля с самой машины.
func (s *Server) isLocalOrAuthed(r *http.Request) bool {
	return s.isLocalRequest(r) || s.authSessionValid(r)
}

// authWantsHTML — ждёт ли клиент страницу (тогда редирект на форму входа),
// а не JSON (тогда 401).
func authWantsHTML(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	return strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/html")
}

// sanitizeNext пропускает только относительный путь внутри сайта.
func sanitizeNext(next string) string {
	next = strings.TrimSpace(next)
	if next == "" || !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.HasPrefix(next, `/\`) {
		return "/"
	}
	if strings.ContainsAny(next, "\r\n") {
		return "/"
	}
	return next
}

// handleLogin — одна точка входа: GET отдаёт форму, POST проверяет пароль.
func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		s.handleLoginSubmit(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, POST")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "GET/POST only"})
		return
	}
	s.handleLoginPage(w, r)
}

// handleLoginPage отдаёт форму входа (или, если уже вошли, уводит дальше).
func (s *Server) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	cred := s.authCredsNow()
	next := sanitizeNext(r.URL.Query().Get("next"))
	if s.authSessionValid(r) && !cred.MustChg && r.URL.Query().Get("change") == "" {
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	s.serveHTMLFile(w, r, "login.html")
}

// handleLoginSubmit проверяет логин и пароль и выдаёт cookie.
func (s *Server) handleLoginSubmit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.handleLoginPage(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Redirect(w, r, "/login?err=bad", http.StatusSeeOther)
		return
	}
	next := sanitizeNext(r.PostFormValue("next"))
	ip := s.loginClientIP(r)
	if wait := s.authLockRemaining(ip); wait > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		http.Redirect(w, r, "/login?err=slow&next="+urlQueryEscape(next), http.StatusSeeOther)
		return
	}
	cred := s.authCredsNow()
	login := strings.TrimSpace(r.PostFormValue("login"))
	password := r.PostFormValue("password")
	ok := subtle.ConstantTimeCompare([]byte(login), []byte(cred.Login)) == 1 && cred.check(password)
	if !ok {
		s.authNoteFailure(ip)
		http.Redirect(w, r, "/login?err=1&next="+urlQueryEscape(next), http.StatusSeeOther)
		return
	}
	s.authNoteSuccess(ip)
	http.SetCookie(w, s.authNewCookie(r, cred))
	if cred.MustChg {
		// Пароль по умолчанию — сначала меняем его, дальше никуда не пускаем.
		http.Redirect(w, r, "/login?change=1", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// handleLogout снимает cookie и уводит на форму входа.
func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET, POST")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "GET/POST only"})
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     authCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.requestIsHTTPS(r),
		MaxAge:   -1,
		Expires:  time.Unix(0, 0),
	})
	if r.Method == http.MethodPost && strings.Contains(strings.ToLower(r.Header.Get("Accept")), "application/json") {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// handleAuthStatus — состояние учётной записи для панели настроек.
func (s *Server) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "GET only"})
		return
	}
	cred := s.authCredsNow()
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":       s.authEnabled(),
		"login":         cred.Login,
		"source":        cred.Source,
		"must_change":   cred.MustChg,
		"can_change":    cred.Source != authSourceEnv,
		"authenticated": s.authSessionValid(r),
		"session_hours": int(authSessionTTL / time.Hour),
		"min_password":  authMinPasswordLen,
	})
}

// handleAuthPassword меняет пароль администратора: bcrypt-хеш пишется в
// init.yaml, старые сессии при этом перестают действовать (меняется tag),
// поэтому в ответе выдаётся новая cookie.
func (s *Server) handleAuthPassword(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "POST only"})
		return
	}
	cred := s.authCredsNow()
	if cred.Source == authSourceEnv {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": "password_from_env"})
		return
	}
	defer r.Body.Close()
	var body struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid JSON: " + err.Error()})
		return
	}
	// Пароль по умолчанию уже проверен входом — спрашивать его ещё раз незачем.
	if cred.Source != authSourceDefault && !cred.check(body.Current) {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "wrong_current"})
		return
	}
	if msg := validateNewPassword(body.New, cred.Login); msg != "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": msg})
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(body.New), bcrypt.DefaultCost)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "hash: " + err.Error()})
		return
	}
	s.configWriteMu.Lock()
	cfg := s.GetConfig()
	cfg.Auth.PasswordHash = string(hash)
	err = s.writeConfigFile(cfg)
	s.configWriteMu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	// Старая cookie больше не подходит (tag сменился) — выдаём новую.
	http.SetCookie(w, s.authNewCookie(r, s.authCredsNow()))
	log.Printf("auth: пароль администратора %q изменён", cred.Login)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// validateNewPassword проверяет новый пароль; пустая строка — принят.
func validateNewPassword(pass, login string) string {
	switch {
	case strings.TrimSpace(pass) == "":
		return "password_empty"
	case len(pass) < authMinPasswordLen:
		return fmt.Sprintf("password_too_short:%d", authMinPasswordLen)
	case len(pass) > 72: // bcrypt обрезает всё длиннее 72 байт
		return "password_too_long:72"
	case pass == login:
		return "password_equals_login"
	case pass == app.AuthDefaultPasswd:
		return "password_is_default"
	}
	return ""
}

// writeConfigFile атомарно пишет init.yaml и перечитывает конфиг.
func (s *Server) writeConfigFile(cfg app.Config) error {
	app.ConfigFileMu.Lock()
	defer app.ConfigFileMu.Unlock()
	yamlText, err := app.MarshalYAMLStrict(cfg)
	if err != nil {
		return fmt.Errorf("marshal init.yaml: %w", err)
	}
	if strings.TrimSpace(yamlText) == "" {
		return fmt.Errorf("marshal init.yaml: empty document")
	}
	tmp, err := os.CreateTemp(".", "init.yaml.tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	_ = tmp.Chmod(0o600)
	if _, err := tmp.WriteString(yamlText); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, "init.yaml"); err != nil {
		os.Remove(tmpPath)
		return err
	}
	reloaded, err := app.LoadConfig("init.yaml")
	if err != nil {
		return fmt.Errorf("saved but reload failed: %w", err)
	}
	s.UpdateConfig(reloaded)
	return nil
}

// --- защита от перебора ---

func (s *Server) loginClientIP(r *http.Request) string {
	if ip := s.clientIP(r); ip != nil {
		return ip.String()
	}
	return strings.TrimSpace(r.RemoteAddr)
}

// authLockRemaining — сколько ещё ждать заблокированному адресу.
func (s *Server) authLockRemaining(ip string) time.Duration {
	s.initAuth()
	s.auth.mu.Lock()
	defer s.auth.mu.Unlock()
	f := s.auth.fails[ip]
	if f == nil {
		return 0
	}
	if d := time.Until(f.until); d > 0 {
		return d
	}
	return 0
}

func (s *Server) authNoteFailure(ip string) {
	s.initAuth()
	s.auth.mu.Lock()
	defer s.auth.mu.Unlock()
	if len(s.auth.fails) > 4096 {
		// Мусор от разовых адресов не должен копиться: чистим отработавшие.
		now := time.Now()
		for k, f := range s.auth.fails {
			if f.until.Before(now) && f.count <= authFreeAttempts {
				delete(s.auth.fails, k)
			}
		}
	}
	f := s.auth.fails[ip]
	if f == nil {
		f = &authFailures{}
		s.auth.fails[ip] = f
	}
	f.count++
	if f.count > authFreeAttempts {
		lock := time.Duration(f.count-authFreeAttempts) * authBaseLock
		if lock > authMaxLock {
			lock = authMaxLock
		}
		f.until = time.Now().Add(lock)
	}
}

func (s *Server) authNoteSuccess(ip string) {
	s.initAuth()
	s.auth.mu.Lock()
	delete(s.auth.fails, ip)
	s.auth.mu.Unlock()
}

// urlQueryEscape экранирует значение для строки запроса, оставляя «/» в
// пути next как есть.
func urlQueryEscape(v string) string {
	const hexDigits = "0123456789ABCDEF"
	out := make([]byte, 0, len(v))
	for i := 0; i < len(v); i++ {
		c := v[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' || c == '/' {
			out = append(out, c)
			continue
		}
		out = append(out, '%', hexDigits[c>>4], hexDigits[c&0x0f])
	}
	return string(out)
}
