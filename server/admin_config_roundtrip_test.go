package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"jacorange/app"
)

// Сохранение из веб-панели получает JSON полного конфига и не должно терять
// расширенные поля: trusted_proxies, allowed_origins, P2P, лимиты и флаги.
func TestAdminConfigSaveRoundTripsExtendedFields(t *testing.T) {
	cfg := app.DefaultConfig()
	cfg.LogRequests = true
	cfg.TrustedProxies = []string{"127.0.0.1", "10.0.0.0/8"}
	cfg.AllowedOrigins = []string{"https://lampa.example"}
	cfg.AllowUnauthenticatedLocal = true
	cfg.MaxReadFile = 250
	cfg.P2P.Enable = true
	cfg.P2P.ListenPort = 6890
	cfg.P2P.ExternalAddr = "198.51.100.7:6890"
	cfg.P2P.Federation.Enable = true
	cfg.P2P.Federation.BootstrapPeers = []string{"peer-a", "peer-b"}
	cfg.LiveSearch.Trackers = []string{"kinozal"}
	cfg.GlobalProxy = []app.ProxySettings{{
		Pattern: `\.example`,
		UseAuth: true, Username: "u", Password: "p",
		List: []string{"socks5://127.0.0.1:9050"},
	}}
	cfg.Auth.PasswordHash = "keep-this-hash"

	s, dir := newAuthServer(t, cfg)
	s.UpdateConfig(cfg)

	// Как и браузерная форма: GET полного конфига → POST его же JSON.
	rec := httptest.NewRecorder()
	s.handleAdminConfigGet(rec, localReq(http.MethodGet, "/admin/config", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /admin/config: %d %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("GET body is not JSON: %v", err)
	}
	// Имитируем редактирование одного поля в форме.
	payload["listenport"] = float64(9123)
	body, _ := json.Marshal(payload)

	rec = httptest.NewRecorder()
	req := localReq(http.MethodPost, "/admin/config", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	s.handleAdminConfigSave(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /admin/config: %d %s", rec.Code, rec.Body.String())
	}

	reloaded, err := app.LoadConfig(dir + "/init.yaml")
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if reloaded.ListenPort != 9123 {
		t.Errorf("ListenPort = %d, want edited 9123", reloaded.ListenPort)
	}
	if !reloaded.LogRequests {
		t.Error("logRequests потерян при сохранении")
	}
	if !reflect.DeepEqual(reloaded.TrustedProxies, cfg.TrustedProxies) {
		t.Errorf("TrustedProxies = %v, want %v", reloaded.TrustedProxies, cfg.TrustedProxies)
	}
	if !reflect.DeepEqual(reloaded.AllowedOrigins, cfg.AllowedOrigins) {
		t.Errorf("AllowedOrigins = %v, want %v", reloaded.AllowedOrigins, cfg.AllowedOrigins)
	}
	if !reloaded.AllowUnauthenticatedLocal || reloaded.MaxReadFile != cfg.MaxReadFile {
		t.Errorf("флаги/лимиты потеряны: local=%v maxread=%d",
			reloaded.AllowUnauthenticatedLocal, reloaded.MaxReadFile)
	}
	if !reloaded.P2P.Enable || reloaded.P2P.ListenPort != cfg.P2P.ListenPort ||
		reloaded.P2P.ExternalAddr != cfg.P2P.ExternalAddr ||
		!reflect.DeepEqual(reloaded.P2P.Federation.BootstrapPeers, cfg.P2P.Federation.BootstrapPeers) {
		t.Errorf("P2P потерян: %+v", reloaded.P2P)
	}
	if !reflect.DeepEqual(reloaded.LiveSearch.Trackers, cfg.LiveSearch.Trackers) {
		t.Errorf("LiveSearch.Trackers = %v, want %v", reloaded.LiveSearch.Trackers, cfg.LiveSearch.Trackers)
	}
	if !reflect.DeepEqual(reloaded.GlobalProxy, cfg.GlobalProxy) {
		t.Errorf("GlobalProxy = %+v, want %+v", reloaded.GlobalProxy, cfg.GlobalProxy)
	}
	if reloaded.Auth.PasswordHash != "keep-this-hash" {
		t.Errorf("Auth.PasswordHash = %q, want preserved", reloaded.Auth.PasswordHash)
	}
}

// Частичный POST (как в старых клиентах) накладывается на текущий конфиг и не
// затирает расширенные поля. Мутация результата GetConfig не должна менять
// живой конфиг через общий backing array slice-полей.
func TestAdminConfigSavePartialPreservesAndIsolation(t *testing.T) {
	cfg := app.DefaultConfig()
	cfg.TrustedProxies = []string{"127.0.0.1"}
	cfg.P2P.Federation.BootstrapPeers = []string{"peer"}
	cfg.GlobalProxy = []app.ProxySettings{{Pattern: "x", List: []string{"socks5://127.0.0.1:9050"}}}
	s, dir := newAuthServer(t, cfg)
	s.UpdateConfig(cfg)

	// Мутируем получтую копию — живой конфиг не должен измениться.
	got := s.GetConfig()
	got.TrustedProxies[0] = "mutated"
	got.P2P.Federation.BootstrapPeers[0] = "mutated"
	got.GlobalProxy[0].List[0] = "mutated"
	if live := s.GetConfig(); live.TrustedProxies[0] != "127.0.0.1" ||
		live.P2P.Federation.BootstrapPeers[0] != "peer" ||
		live.GlobalProxy[0].List[0] != "socks5://127.0.0.1:9050" {
		t.Fatalf("GetConfig делит slice с живым конфигом: %+v", live)
	}

	rec := httptest.NewRecorder()
	s.handleAdminConfigSave(rec, localReq(http.MethodPost, "/admin/config", strings.NewReader(`{"Selezen":{"parseDelay":4321}}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST: %d %s", rec.Code, rec.Body.String())
	}
	reloaded, err := app.LoadConfig(dir + "/init.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Selezen.ParseDelay != 4321 {
		t.Errorf("Selezen.ParseDelay = %d, want 4321", reloaded.Selezen.ParseDelay)
	}
	if len(reloaded.TrustedProxies) != 1 || reloaded.TrustedProxies[0] != "127.0.0.1" ||
		len(reloaded.P2P.Federation.BootstrapPeers) != 1 ||
		len(reloaded.GlobalProxy) != 1 || reloaded.GlobalProxy[0].List[0] != "socks5://127.0.0.1:9050" {
		t.Errorf("частичное сохранение потеряло расширенные поля: %+v / %+v / %+v",
			reloaded.TrustedProxies, reloaded.P2P.Federation.BootstrapPeers, reloaded.GlobalProxy)
	}
}
