package app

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
// (the default) jacred keeps using the bucket-file store under Data/fdb, so an
// existing installation upgrades without touching init.yaml.
type PostgresSettings struct {
	Enable bool `json:"enable"`
	// DSN is a standard libpq connection string, e.g.
	// postgres://user:pass@localhost:5432/jacred?sslmode=disable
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

// FlareSolverrSettings points jacred at an external Byparr / FlareSolverr
// service — the Cloudflare challenge is solved in that container, jacred only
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

type Config struct {
	ListenIP   string `json:"listenip"`
	ListenPort int    `json:"listenport"`
	// Scheduler runs the jobs in SchedulerFile from inside the process, so a
	// deployment needs no system cron. Off by default: the deployed crontab
	// keeps working, and enabling both would run every job twice.
	Scheduler           bool                 `json:"scheduler"`
	SchedulerFile       string               `json:"schedulerfile"`
	APIKey              string               `json:"apikey,omitempty"`
	DevKey              string               `json:"devkey,omitempty"`
	MergeDuplicates     bool                 `json:"mergeduplicates"`
	MergeNumDuplicates  bool                 `json:"mergenumduplicates"`
	Log                 bool                 `json:"log"`
	LogParsers          bool                 `json:"logParsers"`
	LogRequests         bool                 `json:"logRequests"`
	LogFdb              bool                 `json:"logFdb"`
	LogFdbRetentionDays int                  `json:"logFdbRetentionDays"`
	LogFdbMaxSizeMb     int                  `json:"logFdbMaxSizeMb"`
	LogFdbMaxFiles      int                  `json:"logFdbMaxFiles"`
	FDBPathLevels       int                  `json:"fdbPathLevels"`
	OpenStats           bool                 `json:"openstats"`
	OpenSync            bool                 `json:"opensync"`
	OpenSyncV1          bool                 `json:"opensync_v1"`
	Web                 bool                 `json:"web"`
	SyncAPI             string               `json:"syncapi,omitempty"`
	SyncTrackers        []string             `json:"synctrackers,omitempty"`
	DisableTrackers     []string             `json:"disable_trackers,omitempty"`
	SyncSport           bool                 `json:"syncsport"`
	SyncSpidr           bool                 `json:"syncspidr"`
	MaxReadFile         int                  `json:"maxreadfile"`
	MemLimitMB          int                  `json:"memlimit"`
	GCPercent           int                  `json:"gcpercent"`
	Evercache           Evercache            `json:"evercache"`
	Torznab             TorznabSettings      `json:"torznab"`
	TimeStatsUpdate     int                  `json:"timeStatsUpdate"`
	TimeSync            int                  `json:"timeSync"`
	TimeSyncSpidr       int                  `json:"timeSyncSpidr"`
	Tracks              bool                 `json:"tracks"`
	TracksMod           int                  `json:"tracksmod"`
	TracksDelay         int                  `json:"tracksdelay"`
	TracksLog           bool                 `json:"trackslog"`
	TracksAttempt       int                  `json:"tracksatempt"`
	TracksCategory      string               `json:"trackscategory"` // Deprecated: TorrServer category, unused by native analyzer (kept for init.yaml back-compat)
	TracksInterval      TracksIntervalConfig `json:"tracksinterval"`
	TSURI               []string             `json:"tsuri"`           // Deprecated: TorrServer URLs, unused since native analyzer (kept for init.yaml back-compat)
	Postgres            PostgresSettings     `json:"postgres"`        // PostgreSQL storage backend (Enable false → bucket files)
	LiveSearch          LiveSearchSettings   `json:"livesearch"`      // On-demand tracker search for queries the index does not hold
	FlareSolverr        FlareSolverrSettings `json:"flaresolverr"`    // External Byparr / FlareSolverr service
	FlareSolverrGo      FlareSolverrGoConfig `json:"flaresolverr_go"` // Deprecated: embedded browser settings, ignored
	Rutor               TrackerSettings      `json:"Rutor"`
	Megapeer            TrackerSettings      `json:"Megapeer"`
	TorrentBy           TrackerSettings      `json:"TorrentBy"`
	Kinozal             TrackerSettings      `json:"Kinozal"`
	NNMClub             TrackerSettings      `json:"NNMClub"`
	Bitru               TrackerSettings      `json:"Bitru"`
	Toloka              TrackerSettings      `json:"Toloka"`
	Mazepa              TrackerSettings      `json:"Mazepa"`
	Rutracker           TrackerSettings      `json:"Rutracker"`
	Selezen             TrackerSettings      `json:"Selezen"`
	Lostfilm            TrackerSettings      `json:"Lostfilm"`
	Animelayer          TrackerSettings      `json:"Animelayer"`
	Anidub              TrackerSettings      `json:"Anidub"`
	Aniliberty          TrackerSettings      `json:"Aniliberty"`
	Knaben              TrackerSettings      `json:"Knaben"`
	Anistar             TrackerSettings      `json:"Anistar"`
	Anifilm             TrackerSettings      `json:"Anifilm"`
	Leproduction        TrackerSettings      `json:"Leproduction"`
	Korsars             TrackerSettings      `json:"Korsars"`
	Ultradox            TrackerSettings      `json:"Ultradox"`
	Viruseproject       TrackerSettings      `json:"Viruseproject"`
	Anibelka            TrackerSettings      `json:"Anibelka"`
	SubsPlease          TrackerSettings      `json:"SubsPlease"`
	Rudub               TrackerSettings      `json:"Rudub"`
	GlobalProxy         []ProxySettings      `json:"globalproxy"`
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
		TracksCategory:      "jacred",
		TracksInterval:      TracksIntervalConfig{Task0: 180, Task1: 60},
		TSURI:               []string{"http://127.0.0.1:8090"},
		LogFdbRetentionDays: 7,
		Postgres:            PostgresSettings{Enable: false, MaxConns: 15},
		LiveSearch:          LiveSearchSettings{Enable: false, TimeoutMs: DefaultLiveSearchTimeoutMs, CacheSeconds: DefaultLiveSearchCacheSeconds},
		FlareSolverr:        FlareSolverrSettings{Enable: true, URL: DefaultFlareSolverrURL, MaxTimeout: DefaultFlareSolverrMaxTimeout},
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
