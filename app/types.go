package app

import (
	"sort"
	"strconv"
	"strings"
	"time"
)

type LoginSettings struct {
	U string `json:"u"`
	P string `json:"p"`
}

type ProxySettings struct {
	Pattern       string   `json:"pattern"`
	UseAuth       bool     `json:"useAuth"`
	BypassOnLocal bool     `json:"BypassOnLocal"`
	Username      string   `json:"username"`
	Password      string   `json:"password"`
	List          []string `json:"list"`
}

type Evercache struct {
	Enable           bool `json:"enable"`
	ValidHour        int  `json:"validHour"`
	MaxOpenWriteTask int  `json:"maxOpenWriteTask"`
	DropCacheTake    int  `json:"dropCacheTake"`
}

// TorznabSettings governs the Torznab XML endpoints only (Sonarr, Radarr,
// Prowlarr). The Jackett JSON endpoint at /api/v2.0/indexers/<x>/results is
// unaffected by it and has no switch, because it predates this and clients
// depend on it.
type TorznabSettings struct {
	Enable bool `json:"enable"`
	// EnrichTitles appends the record's voice tags to the XML title, as
	// `Title | [voice1 voice2].rus`. Sonarr and Radarr match on the title,
	// and a Russian release is identified by its dub more than anything
	// else, so the tags are what make two otherwise identical rows
	// distinguishable in their UI. Off leaves the stored title alone.
	EnrichTitles bool `json:"enrichTitles"`
}

type TracksIntervalConfig struct {
	Task0 int `json:"task0"`
	Task1 int `json:"task1"`
}

type TrackerSettings struct {
	Host               string `json:"host"`
	Alias              string `json:"alias,omitempty"`
	Cookie             string `json:"cookie,omitempty"`
	Log                bool   `json:"log"`
	UseProxy           bool   `json:"useproxy"`
	InsecureSkipVerify bool   `json:"insecureSkipVerify,omitempty"` // skip TLS certificate verification
	FetchMode          string `json:"fetchmode,omitempty"`          // "standard" (default), "flaresolverr"
	// UserAgent overrides the default UA on standard-mode requests. Needed
	// when `cookie` holds a cf_clearance copied from a real browser:
	// Cloudflare binds that cookie to the exact UA that solved the challenge,
	// so sending our own UA invalidates it.
	UserAgent  string        `json:"useragent,omitempty"`
	ReqMinute  int           `json:"reqMinute"`
	ParseDelay int           `json:"parseDelay"`
	Login      LoginSettings `json:"login"`
}

// PostgresSettings selects the PostgreSQL storage backend. With Enable false
// (the default) jacorange keeps using the bucket-file store under Data/fdb, so an
// existing installation upgrades without touching init.yaml.
type PostgresSettings struct {
	Enable bool `json:"enable"`
	// DSN is a standard libpq connection string, e.g.
	// postgres://user:pass@localhost:5432/jacorange?sslmode=disable
	DSN string `json:"dsn"`
	// MaxConns caps the pgxpool size (0 = pgx default, 4 × CPU).
	MaxConns int `json:"max_conns"`
}

// DefaultLiveSearchTimeoutMs is what a client waits for an on-demand search.
// A tracker page is ~0.5-1s and they are asked in parallel, so 8s is several
// times the usual answer; the cap is there for the case where a tracker
// hangs, not for the case where it works.
const DefaultLiveSearchTimeoutMs = 8000

// DefaultLiveSearchCacheSeconds keeps the same query from walking into the
// trackers again while a client is still fanning it out over the four search
// endpoints.
const DefaultLiveSearchCacheSeconds = 600

const (
	// DefaultFlareSolverrURL is the /v1 endpoint of the sidecar container the
	// compose file ships (image: flaresolverr/FlareSolverr, or Byparr).
	DefaultFlareSolverrURL = "http://flaresolverr:8191/v1"
	// DefaultFlareSolverrMaxTimeout is the per-request solve budget in ms.
	DefaultFlareSolverrMaxTimeout = 90000
)

// FlareSolverrSettings points jacorange at an external Byparr / FlareSolverr
// service — the Cloudflare challenge is solved in that container, jacorange only
// speaks its HTTP API (/v1). No browser, Xvfb or driver is ever launched here.
//
// The legacy `flaresolverr_go` block is still parsed (see FlareSolverrGoConfig)
// so an existing init.yaml keeps loading, but its browser_* fields are inert:
// there is no embedded browser left to configure. Only max_concurrent_solves
// still means something.
type FlareSolverrSettings struct {
	// Enable routes CF-gated trackers through the external service.
	Enable bool `json:"enable"`
	// URL of the /v1 endpoint, e.g. http://flaresolverr:8191/v1
	URL string `json:"url"`
	// MaxTimeout is the maxTimeout value sent in each request (ms).
	MaxTimeout int `json:"max_timeout"`
	// MaxConcurrentSolves caps simultaneous in-flight solves. 1 serializes
	// them; 0 keeps the default of 2.
	MaxConcurrentSolves int `json:"max_concurrent_solves,omitempty"`
}

// DefaultMaxPeersCache is how many infohash → peers entries the router keeps
// in RAM. 500k entries is a couple of hundred megabytes of Go maps — the
// number the design settled on for a node that is expected to see the whole
// DHT traffic of a home connection for a day.
const DefaultMaxPeersCache = 500000

// UpdateSettings configures self-update (OTA). Releases come from the GitHub
// releases of UpdateRepoOwner/UpdateRepoName; the asset for the running
// platform is `jacorange-<os>-<arch>`, published by the release workflow
// together with `checksums.txt` — the only validator the updater accepts.
//
// Applying an update takes one of two paths, and the environment picks it:
//   - in a container with a mounted Docker socket — the new image is pulled
//     and the compose service is recreated by a short-lived helper container
//     (Docker OTA); the process that comes up runs the new image;
//   - on a host — the running executable is replaced and the process
//     re-executes itself (exec(2)), so a systemd unit sees no restart.
//
// In a container without the socket there is nothing to replace, and the
// panel only reports that a newer version exists.
type UpdateSettings struct {
	// Enable turns the periodic release check on (and with it the nightly
	// auto-install). Off by default: nothing reaches out to GitHub until an
	// administrator asks for it or presses "Проверить" in the panel, which
	// works regardless of this flag.
	Enable bool `json:"enable"`
	// CheckInterval is the pause between background checks ("6h", "30m").
	// Read live, so a change takes effect without a restart.
	CheckInterval string `json:"check_interval"`
	// Prerelease also considers alpha/beta/rc releases.
	Prerelease bool `json:"prerelease"`
	// GitHubToken is an optional personal access token. The anonymous GitHub
	// API allows 60 requests per hour per IP; a token raises that and is
	// required for a private fork.
	GitHubToken string `json:"github_token"`
	// Docker allows applying an update in a container through the Docker
	// socket. Off — the app only reports the available version.
	Docker bool `json:"docker"`
	// Auto applies a new release without asking, inside the nightly window
	// (03:00–05:00 by the container's local time). A version that already
	// failed is not retried.
	Auto bool `json:"auto"`
}

const (
	// UpdateRepoOwner / UpdateRepoName identify the GitHub repository whose
	// releases are the update source. Constants on purpose: the downloaded
	// binary is verified against the checksums of the same release, and a
	// configurable repository would turn a config field into a way to run
	// arbitrary code.
	UpdateRepoOwner = "iAHTOH"
	UpdateRepoName  = "JacOrange"

	// DefaultUpdateCheckInterval is the pause between background checks used
	// when check_interval is absent or unparsable. Six hours sits well inside
	// the anonymous GitHub API quota (60/h) and is frequent enough that a
	// fresh release shows up the same day.
	DefaultUpdateCheckInterval = 6 * time.Hour
)

// Interval is the effective pause between background checks: an absent or
// unparsable value falls back to DefaultUpdateCheckInterval, and anything under
// a minute is clamped — a tighter poll would only burn the GitHub API quota
// without learning about a release any sooner.
func (s UpdateSettings) Interval() time.Duration {
	d, err := time.ParseDuration(strings.TrimSpace(s.CheckInterval))
	if err != nil || d <= 0 {
		return DefaultUpdateCheckInterval
	}
	if d < time.Minute {
		return time.Minute
	}
	return d
}

// P2PSettings turns on the hybrid jacorange node: the local DHT participant and
// the metadata spider that feed the same PostgreSQL table the trackers write
// to, so a torrent no tracker ever handed us can still be found by info-hash,
// by name on the DHT and through the search API.
//
// Meaningless without postgres.enable: the btih-keyed schema is what makes a
// torrent no tracker knows about storable and searchable at all.
type P2PSettings struct {
	Enable bool `json:"enable"`
	// ListenPort is the UDP port of the DHT node and the port announced to
	// peers (announce_peer, x.pe= in magnets).
	ListenPort int `json:"listen_port"`
	// ExternalAddr is what the outside world sees, "host:port". Empty means
	// "derive from the local address of the DHT socket" — right on a LAN,
	// wrong behind NAT, where it has to be spelled out.
	ExternalAddr string `json:"external_addr"`
	// MaxPeersCache caps the in-memory infohash → peers table.
	MaxPeersCache int `json:"max_peers_cache"`
	// StateDir holds what the engine must not lose: the node key, the routing
	// table, the publish cursor and the published bundles.
	StateDir string `json:"state_dir"`
	// RoutingFile overrides the routing table path (empty = StateDir).
	RoutingFile string                `json:"routing_file"`
	Spider      P2PSpiderSettings     `json:"spider"`
	Federation  P2PFederationSettings `json:"federation"`
}

// P2PSpiderSettings paces the ut_metadata spider: the queue it drains, how
// many infohashes are resolved at once, and how long one of them may take.
type P2PSpiderSettings struct {
	Enable          bool   `json:"enable"`
	Workers         int    `json:"workers"`
	QueueSize       int    `json:"queue_size"`
	MaxConcurrent   int    `json:"max_concurrent"`
	MetadataTimeout string `json:"metadata_timeout"`
}

// P2PFederationSettings configures the BEP 44 federation: this node publishes
// its own torrents as signed bundles and reads the bundles of the peers it
// knows about.
type P2PFederationSettings struct {
	Enable bool `json:"enable"`
	// BootstrapPeers are the public keys (hex, Ed25519) this node subscribes
	// to on start. Subscriptions added at runtime live in p2p_peers and
	// survive in the database; this list is the declarative part.
	BootstrapPeers    []string `json:"bootstrap_peers"`
	PublishInterval   string   `json:"publish_interval"`
	SubscribeInterval string   `json:"subscribe_interval"`
	ItemsPerBundle    int      `json:"items_per_bundle"`
	BundleTTL         string   `json:"bundle_ttl"`
}

// Effective values: every duration and size has a default so a partially
// filled init.yaml still yields a working engine, and the code never has to
// repeat the "if zero then ..." dance.
const (
	DefaultP2PListenPort    = 6881
	DefaultP2PStateDir      = "Data/p2p"
	DefaultP2PSpiderWorkers = 25
	DefaultP2PSpiderQueue   = 4096
	DefaultP2PMetaTimeout   = 30 * time.Second
	DefaultPublishInterval  = 15 * time.Minute
	DefaultSubscribeEvery   = 5 * time.Minute
	DefaultItemsPerBundle   = 500
	DefaultBundleTTL        = 24 * time.Hour
	DefaultPeersCache       = 500000
)

// Effective fills in every default and normalizes what can be spelled in more
// than one way, so two settings blocks compare equal exactly when they would
// produce the same engine. The config reloader uses it to tell a real change
// from init.yaml being rewritten with the same values.
func (s P2PSettings) Effective() P2PSettings {
	out := P2PSettings{
		Enable:        s.Enable,
		ListenPort:    s.ListenPortOr(),
		ExternalAddr:  strings.TrimSpace(s.ExternalAddr),
		MaxPeersCache: s.CacheSize(),
		StateDir:      s.StateDirPath(),
		RoutingFile:   strings.TrimSpace(s.RoutingFile),
		Spider: P2PSpiderSettings{
			Enable:          s.Spider.Enable,
			Workers:         s.Spider.WorkersOr(),
			QueueSize:       s.Spider.QueueLen(),
			MaxConcurrent:   s.Spider.Concurrent(),
			MetadataTimeout: s.Spider.MetaTimeout().String(),
		},
		Federation: P2PFederationSettings{
			Enable:            s.Federation.Enable,
			BootstrapPeers:    normalizedKeys(s.Federation.BootstrapPeers),
			PublishInterval:   s.Federation.PublishEvery().String(),
			SubscribeInterval: s.Federation.SubscribeEvery().String(),
			ItemsPerBundle:    s.Federation.BundleItems(),
			BundleTTL:         s.Federation.BundleLifetime().String(),
		},
	}
	return out
}

// Same reports whether two effective settings describe the same engine.
// BootstrapPeers is a slice, so the struct itself is not comparable.
func (s P2PSettings) Same(o P2PSettings) bool {
	if s.Enable != o.Enable || s.ListenPort != o.ListenPort || s.ExternalAddr != o.ExternalAddr ||
		s.MaxPeersCache != o.MaxPeersCache || s.StateDir != o.StateDir || s.RoutingFile != o.RoutingFile ||
		s.Spider != o.Spider || s.Federation.Enable != o.Federation.Enable ||
		s.Federation.PublishInterval != o.Federation.PublishInterval ||
		s.Federation.SubscribeInterval != o.Federation.SubscribeInterval ||
		s.Federation.ItemsPerBundle != o.Federation.ItemsPerBundle ||
		s.Federation.BundleTTL != o.Federation.BundleTTL ||
		len(s.Federation.BootstrapPeers) != len(o.Federation.BootstrapPeers) {
		return false
	}
	for i := range s.Federation.BootstrapPeers {
		if s.Federation.BootstrapPeers[i] != o.Federation.BootstrapPeers[i] {
			return false
		}
	}
	return true
}

// normalizedKeys lowercases, trims, dedupes and sorts a public key list: the
// same set of peers written in a different order is the same subscription list.
func normalizedKeys(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, k := range in {
		k = strings.ToLower(strings.TrimSpace(k))
		if k == "" {
			continue
		}
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, k)
	}
	sort.Strings(out)
	if len(out) == 0 {
		return nil
	}
	return out
}

// StateDirPath is where the engine keeps its files.
func (s P2PSettings) StateDirPath() string {
	if v := strings.TrimSpace(s.StateDir); v != "" {
		return v
	}
	return DefaultP2PStateDir
}

// ListenPortOr is the UDP port to bind.
func (s P2PSettings) ListenPortOr() int {
	if s.ListenPort > 0 {
		return s.ListenPort
	}
	return DefaultP2PListenPort
}

// CacheSize is the in-memory peer cache capacity.
func (s P2PSettings) CacheSize() int {
	if s.MaxPeersCache > 0 {
		return s.MaxPeersCache
	}
	return DefaultPeersCache
}

// Workers is the spider worker count.
func (p P2PSpiderSettings) WorkersOr() int {
	if p.Workers > 0 {
		return p.Workers
	}
	return DefaultP2PSpiderWorkers
}

// QueueLen is the spider queue capacity.
func (p P2PSpiderSettings) QueueLen() int {
	if p.QueueSize > 0 {
		return p.QueueSize
	}
	return DefaultP2PSpiderQueue
}

// Concurrent is the ut_metadata fetch budget. It is capped by the worker count:
// a semaphore wider than the pool never blocks and only hides the real limit.
func (p P2PSpiderSettings) Concurrent() int {
	n := p.MaxConcurrent
	if n <= 0 {
		n = p.WorkersOr()
	}
	return n
}

// MetaTimeout is how long one info dictionary may take.
func (p P2PSpiderSettings) MetaTimeout() time.Duration {
	return parseDurationOr(p.MetadataTimeout, DefaultP2PMetaTimeout)
}

// PublishEvery is the delta export interval.
func (f P2PFederationSettings) PublishEvery() time.Duration {
	return parseDurationOr(f.PublishInterval, DefaultPublishInterval)
}

// SubscribeEvery is the peer poll interval.
func (f P2PFederationSettings) SubscribeEvery() time.Duration {
	return parseDurationOr(f.SubscribeInterval, DefaultSubscribeEvery)
}

// BundleItems is the smallest delta worth publishing.
func (f P2PFederationSettings) BundleItems() int {
	if f.ItemsPerBundle > 0 {
		return f.ItemsPerBundle
	}
	return DefaultItemsPerBundle
}

// BundleLifetime is how long a published bundle stays on disk.
func (f P2PFederationSettings) BundleLifetime() time.Duration {
	return parseDurationOr(f.BundleTTL, DefaultBundleTTL)
}

func parseDurationOr(v string, def time.Duration) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return def
	}
	if d, err := time.ParseDuration(v); err == nil && d > 0 {
		return d
	}
	// A bare number is seconds — the shape older configs used.
	if n, err := strconv.Atoi(v); err == nil && n > 0 {
		return time.Duration(n) * time.Second
	}
	return def
}

// LiveSearchSettings makes a search that finds nothing in the local index go
// out to the trackers right now — the way Jackett answers a client: ask the
// sites, put what comes back into the index, answer with it.
//
// Without this the only way a query exists in the index is if a parse sweep
// has already walked past it, which for a fresh index means a search for a
// title nobody parsed yet is simply empty.
type LiveSearchSettings struct {
	// Enable turns the on-demand lookup on.
	Enable bool `json:"enable"`
	// TimeoutMs is the whole budget a caller waits: the HTTP request is held
	// open for at most this long while the trackers are asked in parallel.
	TimeoutMs int `json:"timeout_ms"`
	// CacheSeconds is how long the *same* query is not asked again. A client
	// (Lampa, Prowlarr) sends the same title to several endpoints in a row —
	// v1.0/torrents, qualitys, Jackett, torznab — and without this every one
	// of them would walk into the trackers again.
	CacheSeconds int `json:"cache_seconds"`
	// Trackers lists which trackers answer on-demand searches. Empty means
	// every tracker that implements QuickSearch.
	Trackers []string `json:"trackers,omitempty"`
}

// FlareSolverrGoConfig is the retired embedded-browser block. It is parsed so
// old init.yaml files still load; every field except MaxConcurrentSolves (which
// is honoured as a fallback for FlareSolverrSettings.MaxConcurrentSolves) is
// ignored.
type FlareSolverrGoConfig struct {
	MaxConcurrentSolves int    `json:"max_concurrent_solves,omitempty"` // 1 serializes browser work; 0 keeps the existing limit of 2
	BrowserBackend      string `json:"browser_backend,omitempty"`       // "auto" (default) | "chromedriver" | "geckodriver"
	BrowserPath         string `json:"browser_path,omitempty"`          // path to Chrome/Chromium or Firefox/Camoufox binary
	DriverPath          string `json:"driver_path,omitempty"`           // path to chromedriver or geckodriver binary
	Headless            *bool  `json:"headless,omitempty"`              // nil = default (true)
	ChromeVersion       string `json:"chrome_version,omitempty"`        // pin Chrome for Testing to this version (e.g. "146")
}

// AuthSettings — единственная учётная запись панели: администратор.
// Логин и пароль задаются переменными окружения JACORANGE_AUTH_USER /
// JACORANGE_AUTH_PASSWORD (docker compose) либо здесь. Окружение главнее:
// если пароль задан в compose, панель его не меняет. Если не задано ничего —
// admin / admin с обязательной сменой пароля при первом входе.
type AuthSettings struct {
	// Enable закрывает панель и /admin/* входом по логину и паролю. API для
	// Lampa, Torznab, health и version остаются открытыми.
	Enable bool `json:"enable"`
	// Login — имя администратора (JACORANGE_AUTH_USER перекрывает).
	Login string `json:"login"`
	// PasswordHash — bcrypt-хеш пароля. Заполняется сменой пароля в панели.
	PasswordHash string `json:"password_hash"`
}

// AuthEnvUser / AuthEnvPassword — переменные окружения с учётными данными.
const (
	AuthEnvUser       = "JACORANGE_AUTH_USER"
	AuthEnvPassword   = "JACORANGE_AUTH_PASSWORD"
	AuthDefaultLogin  = "admin"
	AuthDefaultPasswd = "admin"
)

type Config struct {
	ListenIP   string `json:"listenip"`
	ListenPort int    `json:"listenport"`
	// Scheduler runs the jobs in SchedulerFile from inside the process, so a
	// deployment needs no system cron. Off by default: the deployed crontab
	// keeps working, and enabling both would run every job twice.
	Scheduler     bool   `json:"scheduler"`
	SchedulerFile string `json:"schedulerfile"`
	APIKey        string `json:"apikey,omitempty"`
	DevKey        string `json:"devkey,omitempty"`
	// TrustedProxies — IP/CIDR обратных прокси, чьи X-Forwarded-* заголовки
	// можно считать достоверными. Пусто = forwarded-заголовки игнорируются.
	TrustedProxies []string `json:"trusted_proxies,omitempty"`
	// AllowedOrigins — источники, которым разрешены cross-origin запросы к
	// API. Пусто = только same-origin; wildcard не поддерживается.
	AllowedOrigins []string `json:"allowed_origins,omitempty"`
	// AllowUnauthenticatedLocal — legacy-режим: локальные/private адреса
	// могут вызывать /cron, /dev, /debug и /jsondb без входа/ключей.
	// По умолчанию false: локальность IP не считается аутентификацией.
	AllowUnauthenticatedLocal bool                 `json:"allow_unauthenticated_local"`
	MergeDuplicates           bool                 `json:"mergeduplicates"`
	MergeNumDuplicates        bool                 `json:"mergenumduplicates"`
	Log                       bool                 `json:"log"`
	LogParsers                bool                 `json:"logParsers"`
	LogRequests               bool                 `json:"logRequests"`
	LogFdb                    bool                 `json:"logFdb"`
	LogFdbRetentionDays       int                  `json:"logFdbRetentionDays"`
	LogFdbMaxSizeMb           int                  `json:"logFdbMaxSizeMb"`
	LogFdbMaxFiles            int                  `json:"logFdbMaxFiles"`
	FDBPathLevels             int                  `json:"fdbPathLevels"`
	OpenStats                 bool                 `json:"openstats"`
	OpenSync                  bool                 `json:"opensync"`
	OpenSyncV1                bool                 `json:"opensync_v1"`
	Web                       bool                 `json:"web"`
	SyncAPI                   string               `json:"syncapi,omitempty"`
	SyncTrackers              []string             `json:"synctrackers,omitempty"`
	DisableTrackers           []string             `json:"disable_trackers,omitempty"`
	SyncSport                 bool                 `json:"syncsport"`
	SyncSpidr                 bool                 `json:"syncspidr"`
	MaxReadFile               int                  `json:"maxreadfile"`
	MemLimitMB                int                  `json:"memlimit"`
	GCPercent                 int                  `json:"gcpercent"`
	Evercache                 Evercache            `json:"evercache"`
	Torznab                   TorznabSettings      `json:"torznab"`
	TimeStatsUpdate           int                  `json:"timeStatsUpdate"`
	TimeSync                  int                  `json:"timeSync"`
	TimeSyncSpidr             int                  `json:"timeSyncSpidr"`
	Tracks                    bool                 `json:"tracks"`
	TracksMod                 int                  `json:"tracksmod"`
	TracksDelay               int                  `json:"tracksdelay"`
	TracksLog                 bool                 `json:"trackslog"`
	TracksAttempt             int                  `json:"tracksatempt"`
	TracksCategory            string               `json:"trackscategory"` // Deprecated: TorrServer category, unused by native analyzer (kept for init.yaml back-compat)
	TracksInterval            TracksIntervalConfig `json:"tracksinterval"`
	TSURI                     []string             `json:"tsuri"`           // Deprecated: TorrServer URLs, unused since native analyzer (kept for init.yaml back-compat)
	Postgres                  PostgresSettings     `json:"postgres"`        // PostgreSQL storage backend (Enable false → bucket files)
	P2P                       P2PSettings          `json:"p2p"`             // DHT participant + metadata spider + BEP 44 federation
	LiveSearch                LiveSearchSettings   `json:"livesearch"`      // On-demand tracker search for queries the index does not hold
	FlareSolverr              FlareSolverrSettings `json:"flaresolverr"`    // External Byparr / FlareSolverr service
	FlareSolverrGo            FlareSolverrGoConfig `json:"flaresolverr_go"` // Deprecated: embedded browser settings, ignored
	Update                    UpdateSettings       `json:"update"`          // Self-update (OTA) from GitHub releases
	Auth                      AuthSettings         `json:"auth"`            // Единственная учётная запись: администратор панели
	Rutor                     TrackerSettings      `json:"Rutor"`
	Megapeer                  TrackerSettings      `json:"Megapeer"`
	TorrentBy                 TrackerSettings      `json:"TorrentBy"`
	Kinozal                   TrackerSettings      `json:"Kinozal"`
	NNMClub                   TrackerSettings      `json:"NNMClub"`
	Bitru                     TrackerSettings      `json:"Bitru"`
	Toloka                    TrackerSettings      `json:"Toloka"`
	Mazepa                    TrackerSettings      `json:"Mazepa"`
	Rutracker                 TrackerSettings      `json:"Rutracker"`
	Selezen                   TrackerSettings      `json:"Selezen"`
	Lostfilm                  TrackerSettings      `json:"Lostfilm"`
	Animelayer                TrackerSettings      `json:"Animelayer"`
	Anidub                    TrackerSettings      `json:"Anidub"`
	Aniliberty                TrackerSettings      `json:"Aniliberty"`
	Knaben                    TrackerSettings      `json:"Knaben"`
	Anistar                   TrackerSettings      `json:"Anistar"`
	Anifilm                   TrackerSettings      `json:"Anifilm"`
	Leproduction              TrackerSettings      `json:"Leproduction"`
	Korsars                   TrackerSettings      `json:"Korsars"`
	Ultradox                  TrackerSettings      `json:"Ultradox"`
	Viruseproject             TrackerSettings      `json:"Viruseproject"`
	Anibelka                  TrackerSettings      `json:"Anibelka"`
	SubsPlease                TrackerSettings      `json:"SubsPlease"`
	Rudub                     TrackerSettings      `json:"Rudub"`
	GlobalProxy               []ProxySettings      `json:"globalproxy"`
}

func DefaultConfig() Config {
	return Config{
		ListenIP:            "any",
		ListenPort:          9117,
		Scheduler:           false,
		SchedulerFile:       "crontab",
		MergeDuplicates:     true,
		MergeNumDuplicates:  true,
		FDBPathLevels:       2,
		OpenStats:           true,
		OpenSync:            true,
		OpenSyncV1:          false,
		Web:                 true,
		DisableTrackers:     []string{},
		SyncSport:           true,
		SyncSpidr:           true,
		MaxReadFile:         200,
		GCPercent:           50,
		Evercache:           Evercache{Enable: true, ValidHour: 1, MaxOpenWriteTask: 500, DropCacheTake: 100},
		Torznab:             TorznabSettings{Enable: true, EnrichTitles: true},
		TimeStatsUpdate:     90,
		TimeSync:            60,
		TimeSyncSpidr:       60,
		Tracks:              false,
		TracksDelay:         20000,
		TracksAttempt:       5,
		TracksCategory:      "jacorange",
		TracksInterval:      TracksIntervalConfig{Task0: 180, Task1: 60},
		TSURI:               []string{"http://127.0.0.1:8090"},
		LogFdbRetentionDays: 7,
		Postgres:            PostgresSettings{Enable: false, MaxConns: 15},
		LiveSearch:          LiveSearchSettings{Enable: false, TimeoutMs: DefaultLiveSearchTimeoutMs, CacheSeconds: DefaultLiveSearchCacheSeconds},
		FlareSolverr:        FlareSolverrSettings{Enable: true, URL: DefaultFlareSolverrURL, MaxTimeout: DefaultFlareSolverrMaxTimeout},
		Update:              UpdateSettings{Enable: false, CheckInterval: DefaultUpdateCheckInterval.String(), Docker: true},
		Auth:                AuthSettings{Enable: true, Login: AuthDefaultLogin},
		Rutor:               TrackerSettings{Host: "https://rutor.is", ReqMinute: 8, ParseDelay: 7000},
		Megapeer:            TrackerSettings{Host: "https://megapeer.vip", ReqMinute: 8, ParseDelay: 7000},
		TorrentBy:           TrackerSettings{Host: "https://torrent.by", ReqMinute: 8, ParseDelay: 7000, InsecureSkipVerify: true},
		Kinozal:             TrackerSettings{Host: "https://kinozal.guru", ReqMinute: 8, ParseDelay: 7000},
		NNMClub:             TrackerSettings{Host: "https://nnmclub.to", ReqMinute: 8, ParseDelay: 7000},
		Bitru:               TrackerSettings{Host: "https://bitru.org", ReqMinute: 8, ParseDelay: 7000},
		Toloka:              TrackerSettings{Host: "https://toloka.to", ReqMinute: 8, ParseDelay: 7000},
		Mazepa:              TrackerSettings{Host: "https://mazepa.to", ReqMinute: 8, ParseDelay: 7000},
		Rutracker:           TrackerSettings{Host: "https://rutracker.org", ReqMinute: 8, ParseDelay: 7000},
		Selezen:             TrackerSettings{Host: "https://use.selezen.club", ReqMinute: 8, ParseDelay: 7000},
		Lostfilm:            TrackerSettings{Host: "https://www.lostfilm.tv", ReqMinute: 8, ParseDelay: 7000},
		Animelayer:          TrackerSettings{Host: "https://animelayer.ru", ReqMinute: 8, ParseDelay: 7000},
		Anidub:              TrackerSettings{Host: "https://tr.anidub.com", ReqMinute: 8, ParseDelay: 7000},
		Aniliberty:          TrackerSettings{Host: "https://aniliberty.top", ReqMinute: 8, ParseDelay: 7000},
		Knaben:              TrackerSettings{Host: "https://api.knaben.org", ReqMinute: 8, ParseDelay: 7000},
		Anistar:             TrackerSettings{Host: "https://anistar.org", ReqMinute: 8, ParseDelay: 7000},
		Anifilm:             TrackerSettings{Host: "https://anifilm.pro", ReqMinute: 8, ParseDelay: 7000},
		Leproduction:        TrackerSettings{Host: "https://www.le-production.tv", ReqMinute: 8, ParseDelay: 7000},
		Korsars:             TrackerSettings{Host: "https://korsars.pro", ReqMinute: 8, ParseDelay: 7000},
		Ultradox:            TrackerSettings{Host: "https://ultradox.vip", ReqMinute: 8, ParseDelay: 7000},
		Viruseproject:       TrackerSettings{Host: "https://viruseproject.tv", ReqMinute: 8, ParseDelay: 7000},
		Anibelka:            TrackerSettings{Host: "https://anibelka.com", ReqMinute: 8, ParseDelay: 7000},
		SubsPlease:          TrackerSettings{Host: "https://subsplease.org", ReqMinute: 30, ParseDelay: 1000},
		Rudub:               TrackerSettings{Host: "https://rudub.world", ReqMinute: 8, ParseDelay: 7000},
		GlobalProxy:         []ProxySettings{{Pattern: `\.onion`, List: []string{"socks5://127.0.0.1:9050"}}},
	}
}
