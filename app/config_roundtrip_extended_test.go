package app

import (
	"reflect"
	"testing"
)

// Полный набор расширенных полей конфига должен переживать запись init.yaml
// и обратное чтение. Иначе сохранение из веб-панели молча сбрасывает
// доверительные прокси, P2P, лимиты и прочие настройки, которых нет в форме.
func TestMarshalYAMLRoundTripsAllExtendedFields(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Log = true
	cfg.LogParsers = true
	cfg.LogRequests = true
	cfg.TrustedProxies = []string{"127.0.0.1", "10.0.0.0/8"}
	cfg.AllowedOrigins = []string{"https://lampa.example", "http://localhost:8080"}
	cfg.AllowUnauthenticatedLocal = true
	cfg.MaxReadFile = 321
	cfg.GCPercent = 35
	cfg.TimeStatsUpdate = 42
	cfg.SyncSport = false
	cfg.SyncSpidr = false
	cfg.SyncTrackers = []string{"Korsars", "Kinozal"}
	cfg.DisableTrackers = []string{"Mazepa"}
	cfg.Postgres.MaxConns = 27
	cfg.P2P.Enable = true
	cfg.P2P.ListenPort = 6889
	cfg.P2P.ExternalAddr = "203.0.113.5:6889"
	cfg.P2P.MaxPeersCache = 12345
	cfg.P2P.StateDir = "Data/p2p-custom"
	cfg.P2P.RoutingFile = "Data/p2p-custom/routing.json"
	cfg.P2P.Spider = P2PSpiderSettings{
		Enable: true, Workers: 33, QueueSize: 2048, MaxConcurrent: 11, MetadataTimeout: "45s",
	}
	cfg.P2P.Federation = P2PFederationSettings{
		Enable: true, BootstrapPeers: []string{"peer-two", "peer-one"},
		PublishInterval: "7m", SubscribeInterval: "2m", ItemsPerBundle: 77, BundleTTL: "6h",
	}
	cfg.Torznab = TorznabSettings{Enable: false, EnrichTitles: false}
	cfg.LiveSearch = LiveSearchSettings{
		Enable: true, TimeoutMs: 4321, CacheSeconds: 123, Trackers: []string{"korsars", "kinozal"},
	}
	cfg.FlareSolverr = FlareSolverrSettings{
		Enable: false, URL: "http://solver.internal:8191/v1", MaxTimeout: 55000, MaxConcurrentSolves: 3,
	}
	cfg.Update = UpdateSettings{
		Enable: true, CheckInterval: "15m", Prerelease: true,
		GitHubToken: "ghp_test_token", Docker: false, Auto: true,
	}
	cfg.Auth = AuthSettings{Enable: false, Login: "root", PasswordHash: "$2a$10$hash"}
	cfg.Korsars.UseProxy = true
	cfg.Korsars.InsecureSkipVerify = true
	cfg.Korsars.FetchMode = "flaresolverr"
	cfg.Korsars.UserAgent = "custom-ua"
	cfg.Korsars.Log = true
	cfg.Korsars.ParseDelay = 1234
	cfg.Korsars.Login.U = "korsars-user"
	cfg.Korsars.Login.P = "korsars-pass"
	cfg.GlobalProxy = []ProxySettings{{
		Pattern: `korsars\.is`, UseAuth: true, BypassOnLocal: true,
		Username: "proxy-user", Password: "proxy-pass",
		List: []string{"socks5://127.0.0.1:9050"},
	}}

	out := MarshalYAML(cfg)
	var back Config
	parseYAMLIntoConfig(out, &back)

	if back.Log != cfg.Log || back.LogParsers != cfg.LogParsers || back.LogRequests != cfg.LogRequests {
		t.Errorf("logging flags lost: log=%v parsers=%v requests=%v",
			back.Log, back.LogParsers, back.LogRequests)
	}
	if !reflect.DeepEqual(back.TrustedProxies, cfg.TrustedProxies) {
		t.Errorf("TrustedProxies = %v, want %v", back.TrustedProxies, cfg.TrustedProxies)
	}
	if !reflect.DeepEqual(back.AllowedOrigins, cfg.AllowedOrigins) {
		t.Errorf("AllowedOrigins = %v, want %v", back.AllowedOrigins, cfg.AllowedOrigins)
	}
	if !back.AllowUnauthenticatedLocal || back.MaxReadFile != cfg.MaxReadFile ||
		back.GCPercent != cfg.GCPercent || back.TimeStatsUpdate != cfg.TimeStatsUpdate {
		t.Errorf("server/runtime fields lost: %+v", back)
	}
	if back.SyncSport != cfg.SyncSport || back.SyncSpidr != cfg.SyncSpidr ||
		!reflect.DeepEqual(back.SyncTrackers, cfg.SyncTrackers) ||
		!reflect.DeepEqual(back.DisableTrackers, cfg.DisableTrackers) {
		t.Errorf("sync fields lost: sport=%v spidr=%v trackers=%v disable=%v",
			back.SyncSport, back.SyncSpidr, back.SyncTrackers, back.DisableTrackers)
	}
	if back.Postgres.MaxConns != cfg.Postgres.MaxConns {
		t.Errorf("Postgres.MaxConns = %d, want %d", back.Postgres.MaxConns, cfg.Postgres.MaxConns)
	}
	if !reflect.DeepEqual(back.P2P, cfg.P2P) {
		t.Errorf("P2P lost:\n got  %+v\n want %+v", back.P2P, cfg.P2P)
	}
	if back.Torznab != cfg.Torznab {
		t.Errorf("Torznab = %+v, want %+v", back.Torznab, cfg.Torznab)
	}
	if !reflect.DeepEqual(back.LiveSearch, cfg.LiveSearch) {
		t.Errorf("LiveSearch = %+v, want %+v", back.LiveSearch, cfg.LiveSearch)
	}
	if back.FlareSolverr != cfg.FlareSolverr {
		t.Errorf("FlareSolverr = %+v, want %+v", back.FlareSolverr, cfg.FlareSolverr)
	}
	if back.Update != cfg.Update {
		t.Errorf("Update = %+v, want %+v", back.Update, cfg.Update)
	}
	if back.Auth != cfg.Auth {
		t.Errorf("Auth = %+v, want %+v", back.Auth, cfg.Auth)
	}
	// reqMinute намеренно не пишется в init.yaml (устаревший ключ).
	wantKorsars := cfg.Korsars
	wantKorsars.ReqMinute = back.Korsars.ReqMinute
	if back.Korsars != wantKorsars {
		t.Errorf("Korsars = %+v, want %+v", back.Korsars, wantKorsars)
	}
	if !reflect.DeepEqual(back.GlobalProxy, cfg.GlobalProxy) {
		t.Errorf("GlobalProxy = %+v, want %+v", back.GlobalProxy, cfg.GlobalProxy)
	}
}

// `globalproxy: []` — явное «прокси нет». Раньше эта форма не распознавалась,
// и после перезапуска возвращался дефолтный .onion-прокси.
func TestEmptyInlineGlobalProxyClearsDefault(t *testing.T) {
	cfg := DefaultConfig()
	if len(cfg.GlobalProxy) == 0 {
		t.Fatal("setup: default config should ship a proxy entry")
	}
	parseYAMLIntoConfig("globalproxy: []\n", &cfg)
	if len(cfg.GlobalProxy) != 0 {
		t.Fatalf("GlobalProxy = %+v, want empty after `globalproxy: []`", cfg.GlobalProxy)
	}
}

// CloneConfig обязан копировать все slice-поля (и вложенные списки прокси):
// иначе мутирующий получатель портит живой конфиг сервера.
func TestCloneConfigDeepCopiesSlices(t *testing.T) {
	headless := true
	cfg := DefaultConfig()
	cfg.TrustedProxies = []string{"127.0.0.1"}
	cfg.AllowedOrigins = []string{"https://a.example"}
	cfg.SyncTrackers = []string{"Korsars"}
	cfg.DisableTrackers = []string{"Mazepa"}
	cfg.TSURI = []string{"http://ts.example:8090"}
	cfg.LiveSearch.Trackers = []string{"korsars"}
	cfg.P2P.Federation.BootstrapPeers = []string{"peer"}
	cfg.GlobalProxy = []ProxySettings{{Pattern: "x", List: []string{"socks5://127.0.0.1:9050"}}}
	cfg.FlareSolverrGo.Headless = &headless

	clone := CloneConfig(cfg)
	clone.TrustedProxies[0] = "mutated"
	clone.AllowedOrigins[0] = "mutated"
	clone.SyncTrackers[0] = "mutated"
	clone.DisableTrackers[0] = "mutated"
	clone.TSURI[0] = "mutated"
	clone.LiveSearch.Trackers[0] = "mutated"
	clone.P2P.Federation.BootstrapPeers[0] = "mutated"
	clone.GlobalProxy[0].List[0] = "mutated"
	*clone.FlareSolverrGo.Headless = false

	if cfg.TrustedProxies[0] != "127.0.0.1" || cfg.AllowedOrigins[0] != "https://a.example" ||
		cfg.SyncTrackers[0] != "Korsars" || cfg.DisableTrackers[0] != "Mazepa" ||
		cfg.TSURI[0] != "http://ts.example:8090" || cfg.LiveSearch.Trackers[0] != "korsars" ||
		cfg.P2P.Federation.BootstrapPeers[0] != "peer" ||
		cfg.GlobalProxy[0].List[0] != "socks5://127.0.0.1:9050" ||
		!*cfg.FlareSolverrGo.Headless {
		t.Fatalf("CloneConfig shares backing storage with the original: %+v", cfg)
	}
}
