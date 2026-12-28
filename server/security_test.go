package server

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"

	"jacorange/app"
)

func middlewareTestHandler(s *Server) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	return s.middleware(mux)
}

func requestWithRemote(method, target, remote string) *http.Request {
	r := httptest.NewRequest(method, target, nil)
	if remote != "" {
		r.RemoteAddr = remote
	}
	return r
}

func TestTrustedProxyClientIP(t *testing.T) {
	cfg := app.DefaultConfig()
	cfg.TrustedProxies = []string{"127.0.0.1", "10.0.0.0/8"}
	s := &Server{Config: cfg}

	// Публичный клиент с поддельным XFF: заголовок не должен учитываться.
	r := requestWithRemote(http.MethodGet, "/", "8.8.8.8:4321")
	r.Header.Set("X-Forwarded-For", "127.0.0.1")
	if ip := s.clientIP(r); ip == nil || ip.String() != "8.8.8.8" {
		t.Errorf("недоверенный клиент: clientIP=%v, ожидался 8.8.8.8", ip)
	}

	// Доверенный прокси передаёт реальный внешний адрес.
	r = requestWithRemote(http.MethodGet, "/", "127.0.0.1:4321")
	r.Header.Set("X-Forwarded-For", "203.0.113.10")
	if ip := s.clientIP(r); ip == nil || ip.String() != "203.0.113.10" {
		t.Errorf("доверенный прокси: clientIP=%v, ожидался 203.0.113.10", ip)
	}

	// Цепочка: справа доверенный прокси, левее подделанный клиентом адрес —
	// берём первый недоверенный справа.
	r = requestWithRemote(http.MethodGet, "/", "10.1.2.3:4321")
	r.Header.Set("X-Forwarded-For", "198.51.100.7, 203.0.113.10")
	if ip := s.clientIP(r); ip == nil || ip.String() != "203.0.113.10" {
		t.Errorf("цепочка XFF: clientIP=%v, ожидался 203.0.113.10", ip)
	}

	// Прокси из CIDR 10/8 с X-Real-IP при отсутствии XFF.
	r = requestWithRemote(http.MethodGet, "/", "10.9.9.9:4321")
	r.Header.Set("X-Real-IP", "198.51.100.9")
	if ip := s.clientIP(r); ip == nil || ip.String() != "198.51.100.9" {
		t.Errorf("X-Real-IP от доверенного прокси: clientIP=%v", ip)
	}
}

func TestTrustedProxyDeterminesLocalness(t *testing.T) {
	cfg := app.DefaultConfig()
	cfg.TrustedProxies = []string{"127.0.0.1"}
	s := &Server{Config: cfg}

	// Через доверенный прокси пришёл внешний клиент — он не локальный.
	r := requestWithRemote(http.MethodGet, "/admin/config", "127.0.0.1:4321")
	r.Header.Set("X-Forwarded-For", "203.0.113.10")
	if s.isLocalRequest(r) {
		t.Error("внешний клиент за доверенным прокси признан локальным")
	}

	// Без доверия прокси XFF игнорируется.
	cfg.TrustedProxies = nil
	s = &Server{Config: cfg}
	r = requestWithRemote(http.MethodGet, "/admin/config", "127.0.0.1:4321")
	r.Header.Set("X-Forwarded-For", "203.0.113.10")
	if !s.isLocalRequest(r) {
		t.Error("loopback без trusted_proxies должен считаться локальным")
	}
}

func TestRequestIsHTTPSHonoursForwardedProtoOnlyFromTrustedProxy(t *testing.T) {
	cfg := app.DefaultConfig()
	cfg.TrustedProxies = []string{"10.0.0.0/8"}
	s := &Server{Config: cfg}

	r := requestWithRemote(http.MethodGet, "/", "8.8.8.8:443")
	r.Header.Set("X-Forwarded-Proto", "https")
	if s.requestIsHTTPS(r) {
		t.Error("X-Forwarded-Proto от недоверенного адреса не должен приниматься")
	}

	r = requestWithRemote(http.MethodGet, "/", "10.1.1.1:443")
	r.Header.Set("X-Forwarded-Proto", "https")
	if !s.requestIsHTTPS(r) {
		t.Error("X-Forwarded-Proto от доверенного прокси должен приниматься")
	}

	r = requestWithRemote(http.MethodGet, "/", "8.8.8.8:443")
	r.TLS = &tls.ConnectionState{}
	if !s.requestIsHTTPS(r) {
		t.Error("TLS-соединение всегда HTTPS")
	}
}

func TestLocalSurfaceRequiresAuthByDefault(t *testing.T) {
	paths := []string{"/cron/kinozal/parse", "/dev/restorebucket", "/debug/memstats", "/jsondb/load"}
	for _, path := range paths {
		cfg := app.DefaultConfig()
		cfg.Auth.Enable = true
		h := middlewareTestHandler(&Server{Config: cfg})
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, requestWithRemote(http.MethodGet, path, "127.0.0.1:4321"))
		if rec.Code == http.StatusOK {
			t.Errorf("%s: локальный запрос без ключа/сессии получил 200", path)
		}
	}
}

func TestLocalSurfaceAllowsCredentialsAndExplicitFlag(t *testing.T) {
	cfg := app.DefaultConfig()
	cfg.DevKey = "dev-secret"
	h := middlewareTestHandler(&Server{Config: cfg})

	// Локальный без ключа — отказ.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, requestWithRemote(http.MethodGet, "/cron/kinozal/parse", "127.0.0.1:4321"))
	if rec.Code == http.StatusOK {
		t.Error("без devkey локальный /cron не должен открываться")
	}

	// С верным devkey — доступ, в том числе с внешнего адреса: ключ, а не IP.
	for _, path := range []string{"/cron/kinozal/parse", "/dev/restorebucket", "/debug/memstats", "/jsondb/load"} {
		for _, remote := range []string{"127.0.0.1:4321", "203.0.113.10:4321"} {
			rec = httptest.NewRecorder()
			r := requestWithRemote(http.MethodGet, path, remote)
			r.Header.Set("X-Dev-Key", "dev-secret")
			h.ServeHTTP(rec, r)
			if rec.Code != http.StatusOK {
				t.Errorf("с верным devkey %s (%s): %d, ожидался 200", path, remote, rec.Code)
			}
		}
	}

	// Явный флаг возвращает legacy-поведение только для локальных адресов.
	cfg = app.DefaultConfig()
	cfg.AllowUnauthenticatedLocal = true
	cfg.TrustedProxies = []string{"127.0.0.1"}
	h = middlewareTestHandler(&Server{Config: cfg})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, requestWithRemote(http.MethodGet, "/cron/kinozal/parse", "127.0.0.1:4321"))
	if rec.Code != http.StatusOK {
		t.Errorf("allow_unauthenticated_local + loopback: %d, ожидался 200", rec.Code)
	}
	rec = httptest.NewRecorder()
	r := requestWithRemote(http.MethodGet, "/cron/kinozal/parse", "127.0.0.1:4321")
	r.Header.Set("X-Forwarded-For", "203.0.113.10")
	h.ServeHTTP(rec, r)
	if rec.Code == http.StatusOK {
		t.Error("allow_unauthenticated_local не должен открывать внешний адрес за прокси")
	}
}

func TestCORSOnlyTrustedOriginsNoWildcardNoPNA(t *testing.T) {
	cfg := app.DefaultConfig()
	cfg.AllowedOrigins = []string{"https://lampa.example"}
	h := middlewareTestHandler(&Server{Config: cfg})

	rec := httptest.NewRecorder()
	r := requestWithRemote(http.MethodGet, "/api/v1.0/torrents?search=x", "192.0.2.1:1234")
	r.Header.Set("Origin", "https://lampa.example")
	h.ServeHTTP(rec, r)
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "https://lampa.example" {
		t.Errorf("Access-Control-Allow-Origin = %q", got)
	}
	if got := rec.Header().Get("Access-Control-Allow-Private-Network"); got != "" {
		t.Errorf("Allow-Private-Network не должен выставляться: %q", got)
	}

	// Чужой origin не получает CORS-заголовков.
	rec = httptest.NewRecorder()
	r = requestWithRemote(http.MethodGet, "/api/v1.0/torrents?search=x", "192.0.2.1:1234")
	r.Header.Set("Origin", "https://evil.example")
	h.ServeHTTP(rec, r)
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Errorf("чужой origin получил Access-Control-Allow-Origin = %q", got)
	}

	// Пустой список: same-origin only, никакого wildcard.
	cfg = app.DefaultConfig()
	h = middlewareTestHandler(&Server{Config: cfg})
	rec = httptest.NewRecorder()
	r = requestWithRemote(http.MethodGet, "/api/v1.0/torrents?search=x", "192.0.2.1:1234")
	r.Header.Set("Origin", "https://any.example")
	h.ServeHTTP(rec, r)
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Errorf("wildcard CORS остался: %q", got)
	}
	if got := rec.Header().Get("Access-Control-Allow-Private-Network"); got != "" {
		t.Errorf("Allow-Private-Network остался: %q", got)
	}
}

func TestSecurityHeadersPresent(t *testing.T) {
	cfg := app.DefaultConfig()
	h := middlewareTestHandler(&Server{Config: cfg})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, requestWithRemote(http.MethodGet, "/health", "192.0.2.1:1234"))
	hdr := rec.Header()
	for key, want := range map[string]string{
		"X-Content-Type-Options": "nosniff",
		"X-Frame-Options":        "SAMEORIGIN",
	} {
		if got := hdr.Get(key); got != want {
			t.Errorf("%s = %q, ожидалось %q", key, got, want)
		}
	}
	if hdr.Get("Referrer-Policy") == "" {
		t.Error("Referrer-Policy не выставлен")
	}
}
