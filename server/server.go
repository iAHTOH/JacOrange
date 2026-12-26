package server

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"net/http/pprof"
	"runtime"

	"jacorange/app"
	"jacorange/background"
	"jacorange/cron/anibelka"
	"jacorange/cron/anidub"
	"jacorange/cron/anifilm"
	"jacorange/cron/aniliberty"
	"jacorange/cron/animelayer"
	"jacorange/cron/anistar"
	"jacorange/cron/bitru"
	"jacorange/cron/bitruapi"
	"jacorange/cron/kinozal"
	"jacorange/cron/knaben"
	"jacorange/cron/korsars"
	"jacorange/cron/leproduction"
	"jacorange/cron/lostfilm"
	"jacorange/cron/mazepa"
	"jacorange/cron/megapeer"
	"jacorange/cron/nnmclub"
	"jacorange/cron/rudub"
	"jacorange/cron/rutor"
	"jacorange/cron/rutracker"
	"jacorange/cron/selezen"
	"jacorange/cron/subsplease"
	"jacorange/cron/toloka"
	"jacorange/cron/torrentby"
	"jacorange/cron/ultradox"
	"jacorange/cron/viruseproject"
	"sync"
	"sync/atomic"

	selfupdater "github.com/iAHTOH/go-selfupdater"

	"jacorange/core"
	"jacorange/internal/p2p"
	searchpkg "jacorange/search"
	"jacorange/storage"
	"jacorange/tracks"
)

type VersionInfo struct {
	Version   string `json:"version"`
	GitSha    string `json:"gitSha"`
	GitBranch string `json:"gitBranch"`
	BuildDate string `json:"buildDate"`
}

// Stamped by the linker: build_all.sh passes
// -X 'jacorange/server.Version=...' and one flag per variable below.
//
// These have to exist as package-level vars for that to do anything. They did
// not, so -X silently matched no symbol — the Go linker does not fail on an
// unknown one — and every released binary reported version "dev" from the
// hardcoded literal in New(). The defaults here are what a plain `go build`
// (no ldflags) should report, which is exactly "dev".
var (
	Version   = "dev"
	GitSha    = "unknown"
	GitBranch = "unknown"
	BuildDate = ""
)

// buildVersion reports what the linker stamped, falling back to process start
// for the build date so a `go build` still answers with something meaningful.
func buildVersion() VersionInfo {
	date := BuildDate
	if strings.TrimSpace(date) == "" {
		date = time.Now().UTC().Format("2006-01-02 15:04:05 UTC")
	}
	return VersionInfo{Version: Version, GitSha: GitSha, GitBranch: GitBranch, BuildDate: date}
}

type Server struct {
	// Config is the initial immutable snapshot for struct-literal tests; live
	// updates go through liveConfig (atomic.Pointer), never by mutating Config.
	Config              app.Config
	liveConfig          atomic.Pointer[app.Config]
	configWriteMu       sync.Mutex
	updateMu            sync.Mutex
	DB                  storage.Store
	WWWRoot             string
	Version             VersionInfo
	KnabenParser        *knaben.Parser
	AnidubParser        *anidub.Parser
	AnilibertyParser    *aniliberty.Parser
	AnimelayerParser    *animelayer.Parser
	AnistarParser       *anistar.Parser
	AnifilmParser       *anifilm.Parser
	BitruParser         *bitru.Parser
	BitruAPIParser      *bitruapi.Parser
	RutorParser         *rutor.Parser
	MegapeerParser      *megapeer.Parser
	TorrentByParser     *torrentby.Parser
	NNMClubParser       *nnmclub.Parser
	LostfilmParser      *lostfilm.Parser
	RutrackerParser     *rutracker.Parser
	KinozalParser       *kinozal.Parser
	TolokaParser        *toloka.Parser
	SelezenParser       *selezen.Parser
	LeproductionParser  *leproduction.Parser
	MazepaParser        *mazepa.Parser
	KorsarsParser       *korsars.Parser
	UltradoxParser      *ultradox.Parser
	ViruseprojectParser *viruseproject.Parser
	AnibelkaParser      *anibelka.Parser
	SubsPleaseParser    *subsplease.Parser
	// scheduler is always set; whether it fires comes from the config, which
	// it re-reads each tick. It exists here so /admin/scheduler can show what
	// is actually loaded rather than what the file on disk says.
	scheduler   interface{ Jobs() []map[string]any }
	RudubParser *rudub.Parser
	// Runs remembers the outcome of every cron call so /stats/parsers can
	// answer "is this tracker still working" without anyone reading the log.
	Runs     *runStore
	TracksDB *tracks.DB
	cache    *searchCache    // search result cache (5 min TTL)
	live     liveSearchState // on-demand tracker lookups (livesearch.go)
	// dbStats caches /stats/db for a minute: counting 400k rows on every page
	// poll would be a self-inflicted load.
	dbStatsCache dbStatsCache

	// p2p is the DHT/spider/federation node, nil when the engine is off.
	// Owned by cmd.p2pRunner, which sets and clears it on config reloads;
	// p2pErr carries the reason the last attempt failed.
	p2pMu  sync.RWMutex
	p2p    *p2p.Node
	p2pErr string
	// liveOverride substitutes a fake tracker for a real parser in tests.
	liveOverride map[string]quickSearcher

	// jobLimits overrides the watchdog policy for a cron op. Nil means
	// core.JobLimitsForOp, which is what production uses; a test sets it so
	// a stall can be provoked in milliseconds instead of 45 minutes.
	jobLimits func(op string) core.JobLimits

	// bgWG tracks Server-owned background goroutines (RunStatsLoop, live
	// searches and ad-hoc /stats/refresh fires). On shutdown, main.go calls
	// Wait() to give in-flight work a chance to finish before exit.
	bgWG sync.WaitGroup

	// lifecycleMu guards baseCtx and restartHook. baseCtx is the process
	// lifecycle context handed in by cmd/main.go; live searches and the OTA
	// watcher derive from it so shutdown cancels them. restartHook stops
	// application-level background workers and P2P before an OTA restart.
	lifecycleMu sync.RWMutex
	baseCtx     context.Context
	restartHook func()
	restartOnce sync.Once

	// Self-update (OTA), see update.go / update_docker.go. updater is rebuilt
	// by syncUpdater when the settings baked into it change (prerelease,
	// github_token), so the cached status is handed over via updTransferred.
	updMu          sync.RWMutex
	updater        *selfupdater.Updater
	updSig         string
	updCheckedAt   time.Time
	updFailed      string
	updTransferred selfupdater.Status
	// otaMu serializes Docker OTA operations: held from the start until the
	// helper finishes (or, after `prepared`, until the process is replaced).
	otaMu sync.Mutex

	// auth — учётная запись администратора панели: ключ подписи сессий и
	// счётчики неудачных входов (см. auth.go).
	auth *authState
}

// jobLimitsFor is the watchdog policy this server applies to a cron op.
func (s *Server) jobLimitsFor(op string) core.JobLimits {
	if s != nil && s.jobLimits != nil {
		return s.jobLimits(op)
	}
	return core.JobLimitsForOp(op)
}

// SetBaseContext installs the process lifecycle context. Cancelling it stops
// server-owned background work (live searches, the OTA watcher). A nil context
// falls back to context.Background for tests.
func (s *Server) SetBaseContext(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	s.lifecycleMu.Lock()
	s.baseCtx = ctx
	s.lifecycleMu.Unlock()
}

func (s *Server) baseContext() context.Context {
	s.lifecycleMu.RLock()
	ctx := s.baseCtx
	s.lifecycleMu.RUnlock()
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

// SetRestartHook registers the callback that stops background workers and P2P
// before an OTA restart. Called once from cmd/main.go.
func (s *Server) SetRestartHook(fn func()) {
	s.lifecycleMu.Lock()
	s.restartHook = fn
	s.lifecycleMu.Unlock()
}

// stopForRestart flushes runtime state and invokes the restart hook at most
// once. It is shared by the binary and Docker OTA paths.
func (s *Server) stopForRestart() {
	s.restartOnce.Do(func() {
		log.Printf("update: остановка фоновых воркеров и P2P перед перезапуском")
		flushRuntimeState()
		s.lifecycleMu.RLock()
		hook := s.restartHook
		s.lifecycleMu.RUnlock()
		if hook != nil {
			hook()
		}
	})
}

// Background spawns fn as a tracked background goroutine. Server.Wait
// blocks until every Background-spawned goroutine has returned.
func (s *Server) Background(fn func()) {
	s.bgWG.Add(1)
	go func() {
		defer s.bgWG.Done()
		fn()
	}()
}

// Wait blocks until all Background-spawned goroutines return. Use during
// graceful shutdown after http.Server.Shutdown so stats writes complete.
func (s *Server) Wait() {
	s.bgWG.Wait()
}

func New(cfg app.Config, db storage.Store, tracksDB *tracks.DB, wwwroot string) *Server {
	if tracksDB == nil {
		tracksDB = tracks.New("Data")
		_ = tracksDB.Load()
	}
	s := &Server{Config: cfg, DB: db, WWWRoot: wwwroot, Version: buildVersion(), KnabenParser: knaben.New(cfg, db), AnidubParser: anidub.New(cfg, db), AnilibertyParser: aniliberty.New(cfg, db), AnimelayerParser: animelayer.New(cfg, db), AnistarParser: anistar.New(cfg, db, "Data"), AnifilmParser: anifilm.New(cfg, db, "Data"), BitruParser: bitru.New(cfg, db, "Data"), BitruAPIParser: bitruapi.New(cfg, db, "Data"), RutorParser: rutor.New(cfg, db, "Data"), MegapeerParser: megapeer.New(cfg, db), TorrentByParser: torrentby.New(cfg, db, "Data"), NNMClubParser: nnmclub.New(cfg, db, "Data"), LostfilmParser: lostfilm.New(cfg, db), RutrackerParser: rutracker.New(cfg, db, "Data"), KinozalParser: kinozal.New(cfg, db, "Data"), TolokaParser: toloka.New(cfg, db, "Data"), SelezenParser: selezen.New(cfg, db, "Data"), LeproductionParser: leproduction.New(cfg, db, "Data"), MazepaParser: mazepa.New(cfg, db, "Data"), KorsarsParser: korsars.New(cfg, db, "Data"), UltradoxParser: ultradox.New(cfg, db, "Data"), ViruseprojectParser: viruseproject.New(cfg, db, "Data"), AnibelkaParser: anibelka.New(cfg, db, "Data"), SubsPleaseParser: subsplease.New(cfg, db, "Data"), RudubParser: rudub.New(cfg, db, "Data"), TracksDB: tracksDB, Runs: newRunStore(db.DataDirPath()), cache: newSearchCache(5*time.Minute, 10000)}
	s.initUpdater()
	return s
}

// GetConfig returns a thread-safe copy of the current config.
func (s *Server) GetConfig() app.Config {
	if c := s.liveConfig.Load(); c != nil {
		return *c
	}
	return s.Config
}

// UpdateConfig atomically replaces the config for Server, DB, and all parsers.
func (s *Server) UpdateConfig(cfg app.Config) {
	s.updateMu.Lock()
	defer s.updateMu.Unlock()
	c := cfg
	s.liveConfig.Store(&c)

	s.DB.SetConfig(cfg)

	// Самообновление: остальные поля update читаются на лету из конфига,
	// а prerelease и github_token вшиты в апдейтер — пересобираем при смене.
	s.syncUpdater(cfg.Update)

	s.KnabenParser.UpdateConfig(cfg)
	s.AnidubParser.UpdateConfig(cfg)
	s.AnilibertyParser.UpdateConfig(cfg)
	s.AnimelayerParser.UpdateConfig(cfg)
	s.AnistarParser.UpdateConfig(cfg)
	s.AnifilmParser.UpdateConfig(cfg)
	s.BitruParser.UpdateConfig(cfg)
	s.BitruAPIParser.UpdateConfig(cfg)
	s.RutorParser.UpdateConfig(cfg)
	s.MegapeerParser.UpdateConfig(cfg)
	s.TorrentByParser.UpdateConfig(cfg)
	s.NNMClubParser.UpdateConfig(cfg)
	s.LostfilmParser.UpdateConfig(cfg)
	s.RutrackerParser.UpdateConfig(cfg)
	s.KinozalParser.UpdateConfig(cfg)
	s.TolokaParser.UpdateConfig(cfg)
	s.SelezenParser.UpdateConfig(cfg)
	s.LeproductionParser.UpdateConfig(cfg)
	s.MazepaParser.UpdateConfig(cfg)
	s.KorsarsParser.UpdateConfig(cfg)
	s.UltradoxParser.UpdateConfig(cfg)
	s.ViruseprojectParser.UpdateConfig(cfg)
	s.SubsPleaseParser.UpdateConfig(cfg)
	s.RudubParser.UpdateConfig(cfg)
	s.AnibelkaParser.UpdateConfig(cfg)

	s.cache.Invalidate()
	log.Printf("config: updated server, db and all 22 parsers")
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleRoot)
	mux.HandleFunc("/stats", s.handleStats)
	mux.HandleFunc("/settings", s.handleSettings)
	mux.HandleFunc("/trackers", s.handleTrackersPage)
	mux.HandleFunc("/docs", s.handleDocsPage)
	mux.HandleFunc("/api/v1.0/docs", s.handleDocsList)
	mux.HandleFunc("/api/v1.0/docs/", s.handleDocsDoc)
	mux.HandleFunc("/opensearch.xml", s.handleOpenSearch)
	mux.HandleFunc("/health", s.handleHealth)
	mux.HandleFunc("/health/background-jobs", s.handleHealthBackgroundJobs)
	mux.HandleFunc("/version", s.handleVersion)
	mux.HandleFunc("/lastupdatedb", s.handleLastUpdateDB)
	mux.HandleFunc("/api/v1.0/conf", s.handleConf)
	mux.HandleFunc("/api/v1.0/torrents", s.handleTorrents)
	mux.HandleFunc("/api/v1.0/qualitys", s.handleQualitys)
	mux.HandleFunc("/api/v2.0/indexers/", s.handleJackett)
	mux.HandleFunc("/torznab/api", s.handleTorznab)
	mux.HandleFunc("/cron/maintenance/parseallstatus", s.handleParseAllStatus)
	mux.HandleFunc("/api/v1/indexer", s.handleProwlarrIndexer)
	mux.HandleFunc("/api/v1/indexer/", s.handleProwlarrIndexer)
	mux.HandleFunc("/api/v1/search", s.handleProwlarrSearch)
	mux.HandleFunc("/stats/meta", s.handleStatsMeta)
	mux.HandleFunc("/stats/trackers", s.handleStatsTrackers)
	mux.HandleFunc("/stats/trackers/", s.handleStatsTrackers)
	mux.HandleFunc("/stats/torrents", s.handleStatsTorrentsEx)
	mux.HandleFunc("/stats/db", s.handleStatsDB)
	mux.HandleFunc("/sync/conf", s.handleSyncConf)
	mux.HandleFunc("/sync/fdb", s.handleSyncFdb)
	mux.HandleFunc("/sync/fdb/torrents", s.handleSyncFdbTorrents)
	mux.HandleFunc("/sync/torrents", s.handleSyncTorrents)
	mux.HandleFunc("/sync/tracks", s.handleSyncTracks)
	mux.HandleFunc("/sync/tracks/check", s.handleSyncTracksCheck)
	mux.HandleFunc("/jsondb/save", s.handleJSONDBSave)
	mux.HandleFunc("/dev/findcorrupt", s.handleDevFindCorrupt)
	mux.HandleFunc("/dev/restorebucket", s.handleDevRestoreBucket)
	mux.HandleFunc("/dev/updatesize", s.handleDevUpdateSize)
	mux.HandleFunc("/dev/updatesearchname", s.handleDevUpdateSearchName)
	mux.HandleFunc("/dev/removenullvalues", s.handleDevRemoveNullValues)
	mux.HandleFunc("/dev/findduplicatekeys", s.handleDevFindDuplicateKeys)
	mux.HandleFunc("/dev/findemptysearchfields", s.handleDevFindEmptySearchFields)
	mux.HandleFunc("/dev/resetchecktime", s.handleDevResetCheckTime)
	mux.HandleFunc("/dev/updatedetails", s.handleDevUpdateDetails)
	mux.HandleFunc("/dev/fixknabennames", s.handleDevFixKnabenNames)
	mux.HandleFunc("/dev/fixbitrunames", s.handleDevFixBitruNames)
	mux.HandleFunc("/dev/removebucket", s.handleDevRemoveBucket)
	mux.HandleFunc("/dev/testfetch", s.handleDevTestFetch)
	mux.HandleFunc("/dev/fixemptysearchfields", s.handleDevFixEmptySearchFields)
	mux.HandleFunc("/dev/migrateanilibertyurls", s.handleDevMigrateAnilibertyUrls)
	mux.HandleFunc("/dev/removeduplicateaniliberty", s.handleDevRemoveDuplicateAniliberty)
	mux.HandleFunc("/dev/fixanimelayerduplicates", s.handleDevFixAnimelayerDuplicates)
	mux.HandleFunc("/dev/fixkinozalurls", s.handleDevFixKinozalUrls)
	mux.HandleFunc("/dev/fixselezenurls", s.handleDevFixSelezenUrls)
	mux.HandleFunc("/dev/migrateviruseprojecturls", s.handleDevMigrateViruseprojectUrls)
	mux.HandleFunc("/admin/config", s.handleAdminConfig)
	mux.HandleFunc("/admin/tracker-settings", s.handleAdminTrackerSettings)
	mux.HandleFunc("/admin/p2p/status", s.handleAdminP2PStatus)
	mux.HandleFunc("/admin/p2p/portcheck", s.handleAdminP2PPortCheck)
	mux.HandleFunc("/admin/p2p/peers", s.handleAdminP2PPeers)
	mux.HandleFunc("/schedule", s.handleSchedulePage)
	mux.HandleFunc("/admin/scheduler", s.handleAdminScheduler)
	mux.HandleFunc("/admin/cf-domains", s.handleAdminCFDomains)
	mux.HandleFunc("/admin/backup", s.handleAdminBackup)
	mux.HandleFunc("/admin/backup/restore", s.handleAdminBackupRestore)
	// Self-update (OTA): статус, проверка релиза, применение. Как и прочие
	// /admin/*, локальные только — middleware режет их по IP (isLocalOnlyPath).
	// Вход в панель: одна учётная запись, администратор (auth.go).
	mux.HandleFunc("/login", s.handleLogin)
	mux.HandleFunc("/logout", s.handleLogout)
	mux.HandleFunc("/auth/status", s.handleAuthStatus)
	mux.HandleFunc("/admin/auth/password", s.handleAuthPassword)
	mux.HandleFunc("/admin/update", s.handleAdminUpdateStatus)
	mux.HandleFunc("/admin/update/check", s.handleAdminUpdateCheck)
	mux.HandleFunc("/admin/update/apply", s.handleAdminUpdateApply)

	// pprof: live heap/goroutine/CPU profiling. Routes are gated by the
	// middleware's local-only check (see isLocalOnlyPath: "/debug/") and by
	// devKey when configured — pprof exposes process internals and must not
	// be public. Capture a heap snapshot with:
	//   go tool pprof -http :8080 'http://127.0.0.1:9117/debug/pprof/heap'
	// Or inspect raw counters at /debug/memstats.
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	mux.HandleFunc("/debug/memstats", handleMemStats)
	mux.HandleFunc("/debug/freeosmem", handleFreeOSMem)
	mux.HandleFunc("/cron/knaben/parse", s.handleCronKnabenParse)
	mux.HandleFunc("/stats/parsers", s.handleStatsParsers)
	mux.HandleFunc("/stats/refresh", s.handleStatsRefresh)
	mux.HandleFunc("/cron/quicksearch", s.handleCronQuickSearch)
	mux.HandleFunc("/cron/anidub/parse", s.handleCronAnidubParse)
	mux.HandleFunc("/cron/aniliberty/parse", s.handleCronAnilibertyParse)
	mux.HandleFunc("/cron/animelayer/parse", s.handleCronAnimelayerParse)
	mux.HandleFunc("/cron/bitruapi/parse", s.handleCronBitruAPIParse)
	mux.HandleFunc("/cron/bitruapi/parsefromdate", s.handleCronBitruAPIParseFromDate)
	mux.HandleFunc("/cron/bitru/parse", s.handleCronBitruParse)
	mux.HandleFunc("/cron/bitru/updatetasksparse", s.handleCronBitruUpdateTasksParse)
	mux.HandleFunc("/cron/bitru/parsealltask", s.handleCronBitruParseAllTask)
	mux.HandleFunc("/cron/bitru/parselatest", s.handleCronBitruParseLatest)
	mux.HandleFunc("/cron/rutor/parse", s.handleCronRutorParse)
	mux.HandleFunc("/cron/rutor/updatetasksparse", s.handleCronRutorUpdateTasksParse)
	mux.HandleFunc("/cron/rutor/parsealltask", s.handleCronRutorParseAllTask)
	mux.HandleFunc("/cron/rutor/parselatest", s.handleCronRutorParseLatest)
	mux.HandleFunc("/cron/megapeer/parse", s.handleCronMegapeerParse)
	mux.HandleFunc("/cron/torrentby/parse", s.handleCronTorrentByParse)
	mux.HandleFunc("/cron/torrentby/updatetasksparse", s.handleCronTorrentByUpdateTasksParse)
	mux.HandleFunc("/cron/torrentby/parsealltask", s.handleCronTorrentByParseAllTask)
	mux.HandleFunc("/cron/torrentby/parselatest", s.handleCronTorrentByParseLatest)
	mux.HandleFunc("/cron/nnmclub/parse", s.handleCronNNMClubParse)
	mux.HandleFunc("/cron/nnmclub/updatetasksparse", s.handleCronNNMClubUpdateTasksParse)
	mux.HandleFunc("/cron/nnmclub/parsealltask", s.handleCronNNMClubParseAllTask)
	mux.HandleFunc("/cron/nnmclub/parselatest", s.handleCronNNMClubParseLatest)
	mux.HandleFunc("/cron/rutracker/parse", s.handleCronRutrackerParse)
	mux.HandleFunc("/cron/rutracker/updatetasksparse", s.handleCronRutrackerUpdateTasksParse)
	mux.HandleFunc("/cron/rutracker/parsealltask", s.handleCronRutrackerParseAllTask)
	mux.HandleFunc("/cron/rutracker/parselatest", s.handleCronRutrackerParseLatest)
	mux.HandleFunc("/cron/korsars/parse", s.handleCronKorsarsParse)
	mux.HandleFunc("/cron/korsars/updatetasksparse", s.handleCronKorsarsUpdateTasksParse)
	mux.HandleFunc("/cron/korsars/parsealltask", s.handleCronKorsarsParseAllTask)
	mux.HandleFunc("/cron/korsars/parselatest", s.handleCronKorsarsParseLatest)
	mux.HandleFunc("/cron/ultradox/parse", s.handleCronUltradoxParse)
	mux.HandleFunc("/cron/ultradox/updatetasksparse", s.handleCronUltradoxUpdateTasksParse)
	mux.HandleFunc("/cron/ultradox/parsealltask", s.handleCronUltradoxParseAllTask)
	mux.HandleFunc("/cron/ultradox/parselatest", s.handleCronUltradoxParseLatest)
	mux.HandleFunc("/cron/lostfilm/parse", s.handleCronLostfilmParse)
	mux.HandleFunc("/cron/lostfilm/parsepages", s.handleCronLostfilmParsePages)
	mux.HandleFunc("/cron/lostfilm/parseseasonpacks", s.handleCronLostfilmParseSeasonPacks)
	mux.HandleFunc("/cron/lostfilm/verifypage", s.handleCronLostfilmVerifyPage)
	mux.HandleFunc("/cron/lostfilm/stats", s.handleCronLostfilmStats)
	mux.HandleFunc("/cron/kinozal/parse", s.handleCronKinozalParse)
	mux.HandleFunc("/cron/kinozal/updatetasksparse", s.handleCronKinozalUpdateTasksParse)
	mux.HandleFunc("/cron/kinozal/parsealltask", s.handleCronKinozalParseAllTask)
	mux.HandleFunc("/cron/kinozal/parselatest", s.handleCronKinozalParseLatest)
	mux.HandleFunc("/cron/toloka/parse", s.handleCronTolokaParse)
	mux.HandleFunc("/cron/toloka/updatetasksparse", s.handleCronTolokaUpdateTasksParse)
	mux.HandleFunc("/cron/toloka/parsealltask", s.handleCronTolokaParseAllTask)
	mux.HandleFunc("/cron/toloka/parselatest", s.handleCronTolokaParseLatest)
	mux.HandleFunc("/cron/selezen/parse", s.handleCronSelezenParse)
	mux.HandleFunc("/cron/selezen/updatetasksparse", s.handleCronSelezenUpdateTasksParse)
	mux.HandleFunc("/cron/selezen/parsealltask", s.handleCronSelezenParseAllTask)
	mux.HandleFunc("/cron/selezen/parselatest", s.handleCronSelezenParseLatest)
	mux.HandleFunc("/cron/anistar/parse", s.handleCronAnistarParse)
	mux.HandleFunc("/cron/anifilm/parse", s.handleCronAnifilmParse)
	mux.HandleFunc("/cron/leproduction/parse", s.handleCronLeproductionParse)
	mux.HandleFunc("/cron/mazepa/parse", s.handleCronMazepaParse)
	mux.HandleFunc("/cron/mazepa/updatetasksparse", s.handleCronMazepaUpdateTasksParse)
	mux.HandleFunc("/cron/mazepa/parsealltask", s.handleCronMazepaParseAllTask)
	mux.HandleFunc("/cron/mazepa/parselatest", s.handleCronMazepaParseLatest)
	mux.HandleFunc("/cron/viruseproject/parse", s.handleCronViruseprojectParse)
	mux.HandleFunc("/cron/anibelka/parse", s.handleCronAnibelkaParse)
	mux.HandleFunc("/cron/anibelka/updatetasksparse", s.handleCronAnibelkaUpdateTasksParse)
	mux.HandleFunc("/cron/anibelka/parsealltask", s.handleCronAnibelkaParseAllTask)
	mux.HandleFunc("/cron/anibelka/parselatest", s.handleCronAnibelkaParseLatest)
	mux.HandleFunc("/cron/subsplease/parse", s.handleCronSubsPleaseParse)
	mux.HandleFunc("/cron/subsplease/parseshows", s.handleCronSubsPleaseParseShows)
	mux.HandleFunc("/cron/rudub/parse", s.handleCronRudubParse)
	return s.middleware(s.recordCronRuns(mux))
}

func (s *Server) handleRoot(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		s.serveMaybeStatic(w, r)
		return
	}
	s.serveHTMLFile(w, r, "index.html")
}
func (s *Server) handleSchedulePage(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/schedule" && r.URL.Path != "/schedule/" {
		s.serveMaybeStatic(w, r)
		return
	}
	s.serveHTMLFile(w, r, "schedule.html")
}

func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/stats" && r.URL.Path != "/stats/" {
		s.serveMaybeStatic(w, r)
		return
	}
	s.serveHTMLFile(w, r, "stats.html")
}

// handleOpenSearch describes the search page to a browser, so it can be added
// as a search engine and queried from the address bar.
//
// index.html has advertised this with <link rel="search"> from the start, but
// nothing served it — and the page had no searchable URL to point at either,
// since the form searched in place without touching the address bar. Both
// halves are fixed together; one without the other is still broken.
//
// The template is built from the request's own host because a self-hosted
// instance has no canonical address: it is reached by LAN IP, by hostname, or
// through a reverse proxy, and OpenSearch requires an absolute URL.
func (s *Server) handleOpenSearch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	base := requestBaseURL(r)
	doc := `<?xml version="1.0" encoding="UTF-8"?>
<OpenSearchDescription xmlns="http://a9.com/-/spec/opensearch/1.1/">
  <ShortName>JacOrange</ShortName>
  <Description>Поиск торрентов по нескольким трекерам</Description>
  <InputEncoding>UTF-8</InputEncoding>
  <Image width="32" height="32" type="image/png">` + xmlEscape(base+"/img/icon-32.png") + `</Image>
  <Url type="text/html" method="get" template="` + xmlEscape(base+"/?s={searchTerms}") + `"/>
  <moz:SearchForm xmlns:moz="http://www.mozilla.org/2006/browser/search/">` + xmlEscape(base+"/") + `</moz:SearchForm>
</OpenSearchDescription>
`
	w.Header().Set("Content-Type", "application/opensearchdescription+xml; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	_, _ = io.WriteString(w, doc)
}

// requestBaseURL reconstructs the address the client used, honouring the
// forwarding headers a reverse proxy sets — behind one, r.Host and the missing
// TLS state both describe the proxy's back end, not the URL a browser can reach.
func requestBaseURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if v := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")); v != "" {
		scheme = strings.ToLower(strings.TrimSpace(strings.Split(v, ",")[0]))
	}
	host := r.Host
	if v := strings.TrimSpace(r.Header.Get("X-Forwarded-Host")); v != "" {
		host = strings.TrimSpace(strings.Split(v, ",")[0])
	}
	if scheme != "http" && scheme != "https" {
		scheme = "http"
	}
	return scheme + "://" + host
}

// xmlEscape keeps a hostile Host header from breaking out of an attribute.
func xmlEscape(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func (s *Server) handleTrackersPage(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/trackers" && r.URL.Path != "/trackers/" {
		s.serveMaybeStatic(w, r)
		return
	}
	s.serveHTMLFile(w, r, "trackers.html")
}
func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/settings" && r.URL.Path != "/settings/" {
		s.serveMaybeStatic(w, r)
		return
	}
	s.serveHTMLFile(w, r, "settings.html")
}
func (s *Server) handleAdminConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.handleAdminConfigGet(w, r)
	case http.MethodPost:
		s.handleAdminConfigSave(w, r)
	default:
		w.Header().Set("Allow", "GET, POST")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "GET/POST only"})
	}
}
func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeCanonicalJSON(w, http.StatusOK, map[string]string{"status": "OK"})
}
func (s *Server) handleVersion(w http.ResponseWriter, _ *http.Request) {
	writeCanonicalJSON(w, http.StatusOK, s.Version)
}
func (s *Server) handleLastUpdateDB(w http.ResponseWriter, _ *http.Request) {
	writeJSONOrdered(w, http.StatusOK, [][2]any{{"lastupdatedb", s.DB.LastUpdateDB()}})
}
func (s *Server) handleConf(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("apikey")
	if key == "" {
		key = r.URL.Query().Get("apiKey")
	}
	cfg := s.GetConfig()
	valid := cfg.APIKey == "" || (key != "" && subtle.ConstantTimeCompare([]byte(key), []byte(cfg.APIKey)) == 1)
	writeJSONOrdered(w, http.StatusOK, [][2]any{{"apikey", valid}})
}

// jackettPathRe captures the indexer segment, which is a tracker filter.
// It used to be `[^/]+` — matched and then never read, so
// /indexers/rutor/results answered with every tracker while looking like
// it had filtered. The README's own example URL uses that segment.
var jackettPathRe = regexp.MustCompile(`(?i)^/api/v2\.0/indexers/([^/]+)/results$`)

func (s *Server) handleJackett(w http.ResponseWriter, r *http.Request) {
	// The whole /api/v2.0/indexers/ prefix lands here, and Torznab XML lives
	// one segment deeper at .../results/torznab/api. Dispatching rather than
	// registering a second mux pattern keeps one owner for the prefix.
	if torznabPathRe.MatchString(r.URL.Path) {
		s.handleTorznab(w, r)
		return
	}
	m := jackettPathRe.FindStringSubmatch(r.URL.Path)
	if m == nil {
		http.NotFound(w, r)
		return
	}
	indexer := m[1]
	// The indexer comes from the path, so it has to be part of the key — two
	// requests differing only in which tracker they ask for are otherwise the
	// same key. Exactly this bit the Torznab endpoint live on 2026-11-13.
	cacheKey := cacheKeyFor("jackett", strings.ToLower(indexer)+"|"+r.URL.RawQuery)
	if cached, ok := s.cache.Get(cacheKey); ok {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("X-Cache", "HIT")
		w.WriteHeader(http.StatusOK)
		w.Write(cached)
		return
	}
	q := r.URL.Query()
	categoryRaw := firstCategoryValue(q)
	// Jackett's own API spells it `Query`, and url.Values.Get is a plain map
	// lookup — case-sensitive — so a client sending Query= used to get an empty
	// query and no results. Every spelling has to be listed (from PR #1).
	query := firstQueryURL(q, "query", "Query", "q")
	params := storage.SearchParams{
		APIKey:        firstQueryURL(q, "apikey", "apiKey"),
		Query:         query,
		Title:         q.Get("title"),
		TitleOriginal: q.Get("title_original"),
		Year:          atoi(q.Get("year")),
		IsSerial:      parseOptionalInt(q, "is_serial", -1),
		CategoryRaw:   categoryRaw,
		UserAgent:     r.UserAgent(),
	}
	// Local index, then the query fallbacks, then — only if both were empty —
	// an on-demand tracker lookup; see jackettSearchWithLive in livesearch.go.
	res, err := s.jackettSearchWithLive(r.Context(), params)
	if err != nil {
		writeCanonicalJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "jacred": true, "Results": []any{}})
		return
	}
	items := res.Results
	if !aggregateIndexerNames[strings.ToLower(indexer)] {
		items = filterByTracker(items, indexer)
	}
	data := writeCanonicalJSONCached(w, http.StatusOK, map[string]any{"Results": s.buildResults(items, res.RqNum), "jacred": true})
	if data != nil && (len(items) > 0 || !s.liveSearchEnabled()) {
		s.cache.Set(cacheKey, data)
	}
}

func (s *Server) handleTorrents(w http.ResponseWriter, r *http.Request) {
	cacheKey := cacheKeyFor("torrents", r.URL.RawQuery)
	if cached, ok := s.cache.Get(cacheKey); ok {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("X-Cache", "HIT")
		w.WriteHeader(http.StatusOK)
		w.Write(cached)
		return
	}
	q := r.URL.Query()
	search := firstQueryURL(q, "search", "q")
	altname := firstQueryURL(q, "altname", "altName")
	// Resolve raw "tt12345" / "kp326" inputs to a real title before the
	// search hits the local DB. Mirrors the C# original
	// (jacred ApiController.cs:683-711). On API failure we drop the search
	// to empty so the handler returns no results — same behavior as upstream
	// when the metadata service can't translate the id.
	if resolvedSearch, resolvedAlt, ok := resolveKPImdb(r.Context(), search); ok {
		search = resolvedSearch
		if resolvedAlt != "" {
			altname = resolvedAlt
		}
	}
	params := storage.TorrentsParams{
		Search:    search,
		AltName:   altname,
		Exact:     parseBool(firstQueryURL(q, "exact")),
		Type:      firstQueryURL(q, "type"),
		Sort:      firstQueryURL(q, "sort"),
		Tracker:   firstQueryURL(q, "tracker", "trackerName"),
		Voice:     firstQueryURL(q, "voice", "voices"),
		VideoType: firstQueryURL(q, "videotype", "videoType"),
		Relased:   atoi(firstQueryURL(q, "relased", "released")),
		Quality:   atoi(firstQueryURL(q, "quality")),
		Season:    atoi(firstQueryURL(q, "season")),
	}
	items, err := s.DB.TorrentsSearch(params)
	if err == nil && len(items) == 0 {
		// Same fallbacks as the other two search paths (searchfallback.go),
		// except this endpoint can filter by season *and* by year — so both
		// numbers are put to work instead of thrown away, and a request for
		// "Пацаны 2 сезон" stays a request for season 2 rather than widening to
		// every season. An explicit season=/relased= always wins: that is what
		// the caller actually asked for, the other is inferred from prose.
		for _, fb := range searchFallbacks(search) {
			retryParams := params
			retryParams.Search = fb.Query
			if retryParams.Season == 0 {
				retryParams.Season = fb.Season
			}
			if retryParams.Relased == 0 {
				retryParams.Relased = fb.Year
			}
			if retry, retryErr := s.DB.TorrentsSearch(retryParams); retryErr == nil && len(retry) > 0 {
				items = retry
				break
			}
		}
	}
	// Nothing relevant in the index and nothing from the fallbacks: ask the
	// trackers right now (livesearch.go) and read the index again. This is the
	// Jackett behaviour — a client's request is held for a few seconds and
	// whatever the trackers answered is stored and returned.
	//
	// "Nothing relevant" rather than "no rows": a substring hit is not an answer
	// to "180" (searchpkg.RowsRelevant), and settling for it is what made short and
	// numeric titles look like an empty tracker. Both spellings go to the
	// trackers — the client sends the Latin name and the Russian title, and the
	// Russian trackers are asked for the Russian one first.
	if err == nil && !searchpkg.RowsRelevant(items, params.Relased, search, altname) &&
		s.liveSearchQueries(r.Context(), []string{search, altname}) {
		if live, liveErr := s.DB.TorrentsSearch(params); liveErr == nil && len(live) > 0 {
			items = live
		} else if liveErr == nil {
			// The strict re-read drops the rows a tracker just handed over:
			// freshly parsed ones often come with relased=0. One read without
			// the year filter picks them up.
			if params.Relased > 0 {
				soft := params
				soft.Relased = 0
				if live, softErr := s.DB.TorrentsSearch(soft); softErr == nil && len(live) > 0 {
					items = live
				}
			}
		}
		if len(items) == 0 {
			for _, fb := range searchFallbacks(search) {
				retryParams := params
				retryParams.Search = fb.Query
				if retryParams.Season == 0 {
					retryParams.Season = fb.Season
				}
				if retryParams.Relased == 0 {
					retryParams.Relased = fb.Year
				}
				if retry, retryErr := s.DB.TorrentsSearch(retryParams); retryErr == nil && len(retry) > 0 {
					items = retry
					break
				}
			}
		}
	}
	if err != nil {
		writeCanonicalJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	out := make([]map[string]any, 0, len(items))
	for _, i := range items {
		out = append(out, map[string]any{
			"tracker":      i["trackerName"],
			"url":          normalizeDetailURL(i["url"]),
			"title":        i["title"],
			"size":         i["size"],
			"sizeName":     i["sizeName"],
			"createTime":   i["createTime"],
			"updateTime":   i["updateTime"],
			"sid":          i["sid"],
			"pir":          i["pir"],
			"magnet":       i["magnet"],
			"name":         i["name"],
			"originalname": i["originalname"],
			"relased":      i["relased"],
			"videotype":    i["videotype"],
			"quality":      i["quality"],
			"voices":       i["voices"],
			"seasons":      i["seasons"],
			"types":        i["types"],
		})
	}
	data := writeCanonicalJSONCached(w, http.StatusOK, out)
	// An empty answer is not cached while on-demand search is on: the next
	// request has to be allowed to go and look again, and a cached [] would
	// answer it instantly for the next five minutes.
	if data != nil && (len(items) > 0 || !s.liveSearchEnabled()) {
		s.cache.Set(cacheKey, data)
	}
}

func (s *Server) handleQualitys(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	page := parseOptionalInt(q, "page", 1)
	take := parseOptionalInt(q, "take", 1000)
	items, err := s.DB.Qualitys(firstQueryURL(q, "name"), firstQueryURL(q, "originalname", "originalName"), firstQueryURL(q, "type"), page, take)
	if err != nil {
		writeCanonicalJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeCanonicalJSON(w, http.StatusOK, items)
}

func (s *Server) handleCronAnidubParse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	q := r.URL.Query()
	res, err := s.AnidubParser.Parse(cronCtx(r), parseOptionalInt(q, "parseFrom", 0), parseOptionalInt(q, "parseTo", 0))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, res.Status)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": res.Status, "parsed": res.Parsed, "added": res.Added, "updated": res.Updated, "skipped": res.Skipped, "failed": res.Failed, "text": fmt.Sprintf("parsed=%d +%d ~%d =%d failed=%d", res.Parsed, res.Added, res.Updated, res.Skipped, res.Failed)})
}

func (s *Server) handleCronKnabenParse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	q := r.URL.Query()
	res, err := s.KnabenParser.Parse(cronCtx(r), parseOptionalInt(q, "from", 0), parseOptionalInt(q, "size", 300), parseOptionalInt(q, "pages", 1), q.Get("query"), parseOptionalInt(q, "hours", 0), defaultString(q.Get("orderBy"), "date"), q.Get("categories"))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, res.Status)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  res.Status,
		"fetched": res.Fetched,
		"added":   res.Added,
		"updated": res.Updated,
		"skipped": res.Skipped,
		"failed":  res.Failed,
		"text":    fmt.Sprintf("fetched=%d +%d ~%d =%d failed=%d", res.Fetched, res.Added, res.Updated, res.Skipped, res.Failed),
	})
}

func (s *Server) handleCronBitruParse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	res, err := s.BitruParser.Parse(cronCtx(r), parseOptionalInt(r.URL.Query(), "page", 1))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"status": cronErrorStatus(err, res.Status), "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": res.Status, "fetched": res.Fetched, "added": res.Added, "updated": res.Updated, "skipped": res.Skipped, "failed": res.Failed, "by_category": res.PerCategory})
}

func (s *Server) handleCronBitruUpdateTasksParse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	res, err := s.BitruParser.UpdateTasksParse(cronCtx(r))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, "")})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "tasks": res})
}

func (s *Server) handleCronBitruParseAllTask(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	res, err := s.BitruParser.ParseAllTask(cronCtx(r), parseBool(r.URL.Query().Get("force")))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, "")})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": res})
}

func (s *Server) handleCronBitruParseLatest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	res, err := s.BitruParser.ParseLatest(cronCtx(r), parseOptionalInt(r.URL.Query(), "pages", 5))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, "")})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": res})
}

func (s *Server) handleCronAnilibertyParse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	q := r.URL.Query()
	res, err := s.AnilibertyParser.Parse(cronCtx(r), parseOptionalInt(q, "parseFrom", 0), parseOptionalInt(q, "parseTo", 0))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, res.Status)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": res.Status, "parsed": res.Parsed, "added": res.Added, "updated": res.Updated, "skipped": res.Skipped, "failed": res.Failed, "lastPage": res.LastPage, "text": fmt.Sprintf("parsed=%d +%d ~%d =%d failed=%d", res.Parsed, res.Added, res.Updated, res.Skipped, res.Failed)})
}

func (s *Server) handleCronAnimelayerParse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	res, err := s.AnimelayerParser.Parse(cronCtx(r), parseOptionalInt(r.URL.Query(), "maxpage", 1))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, res.Status)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": res.Status, "parsed": res.Parsed, "added": res.Added, "updated": res.Updated, "skipped": res.Skipped, "failed": res.Failed, "text": fmt.Sprintf("parsed=%d +%d ~%d =%d failed=%d", res.Parsed, res.Added, res.Updated, res.Skipped, res.Failed)})
}

func (s *Server) handleCronBitruAPIParse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	q := r.URL.Query()
	res, err := s.BitruAPIParser.Parse(cronCtx(r), parseOptionalInt(q, "limit", 100))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, res.Status)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  res.Status,
		"fetched": res.Fetched,
		"added":   res.Added,
		"updated": res.Updated,
		"skipped": res.Skipped,
		"failed":  res.Failed,
		"text":    fmt.Sprintf("fetched=%d +%d ~%d =%d failed=%d", res.Fetched, res.Added, res.Updated, res.Skipped, res.Failed),
	})
}

func (s *Server) handleCronBitruAPIParseFromDate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	q := r.URL.Query()
	res, err := s.BitruAPIParser.ParseFromDate(cronCtx(r), q.Get("lastnewtor"), parseOptionalInt(q, "limit", 100))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, res.Status)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  res.Status,
		"fetched": res.Fetched,
		"added":   res.Added,
		"updated": res.Updated,
		"skipped": res.Skipped,
		"failed":  res.Failed,
		"text":    fmt.Sprintf("fetched=%d +%d ~%d =%d failed=%d", res.Fetched, res.Added, res.Updated, res.Skipped, res.Failed),
	})
}

func (s *Server) handleCronRutorParse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	res, err := s.RutorParser.Parse(cronCtx(r), parseOptionalInt(r.URL.Query(), "page", 0))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, res.Status)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":      res.Status,
		"fetched":     res.Fetched,
		"added":       res.Added,
		"updated":     res.Updated,
		"skipped":     res.Skipped,
		"failed":      res.Failed,
		"by_category": res.PerCategory,
		"text":        fmt.Sprintf("fetched=%d +%d ~%d =%d failed=%d", res.Fetched, res.Added, res.Updated, res.Skipped, res.Failed),
	})
}

func (s *Server) handleCronRutorUpdateTasksParse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	res, err := s.RutorParser.UpdateTasksParse(cronCtx(r))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, "")})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "tasks": res})
}

func (s *Server) handleCronRutorParseAllTask(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	text, err := s.RutorParser.ParseAllTask(cronCtx(r), parseBool(r.URL.Query().Get("force")))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, "")})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": text})
}

func (s *Server) handleCronRutorParseLatest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	text, err := s.RutorParser.ParseLatest(cronCtx(r), parseOptionalInt(r.URL.Query(), "pages", 5))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, "")})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": text})
}

func (s *Server) handleCronMegapeerParse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	res, err := s.MegapeerParser.Parse(cronCtx(r), parseOptionalInt(r.URL.Query(), "maxpage", 1))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, res.Status)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":      res.Status,
		"fetched":     res.Fetched,
		"added":       res.Added,
		"updated":     res.Updated,
		"skipped":     res.Skipped,
		"failed":      res.Failed,
		"by_category": res.PerCategory,
		"text":        fmt.Sprintf("fetched=%d +%d ~%d =%d failed=%d", res.Fetched, res.Added, res.Updated, res.Skipped, res.Failed),
	})
}

func (s *Server) handleCronTorrentByParse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	res, err := s.TorrentByParser.Parse(cronCtx(r), parseOptionalInt(r.URL.Query(), "page", 0))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, res.Status)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":      res.Status,
		"fetched":     res.Fetched,
		"added":       res.Added,
		"updated":     res.Updated,
		"skipped":     res.Skipped,
		"failed":      res.Failed,
		"by_category": res.PerCategory,
		"text":        fmt.Sprintf("fetched=%d +%d ~%d =%d failed=%d", res.Fetched, res.Added, res.Updated, res.Skipped, res.Failed),
	})
}

func (s *Server) handleCronTorrentByUpdateTasksParse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	res, err := s.TorrentByParser.UpdateTasksParse(cronCtx(r))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, "")})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "tasks": res})
}

func (s *Server) handleCronTorrentByParseAllTask(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	textRes, err := s.TorrentByParser.ParseAllTask(cronCtx(r), parseBool(r.URL.Query().Get("force")))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, "")})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "text": textRes})
}

func (s *Server) handleCronTorrentByParseLatest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	textRes, err := s.TorrentByParser.ParseLatest(cronCtx(r), parseOptionalInt(r.URL.Query(), "pages", 5))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, "")})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "text": textRes})
}

func (s *Server) handleCronRutrackerParse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	res, err := s.RutrackerParser.Parse(cronCtx(r), parseOptionalInt(r.URL.Query(), "page", 0))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, res.Status)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": res.Status, "fetched": res.Fetched, "added": res.Added, "updated": res.Updated, "skipped": res.Skipped, "duplicates": res.Duplicates, "failed": res.Failed, "by_category": res.PerCategory, "text": fmt.Sprintf("fetched=%d +%d ~%d =%d dup=%d failed=%d", res.Fetched, res.Added, res.Updated, res.Skipped, res.Duplicates, res.Failed)})
}

func (s *Server) handleCronRutrackerUpdateTasksParse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	res, err := s.RutrackerParser.UpdateTasksParse(cronCtx(r))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, "")})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "tasks": res})
}

func (s *Server) handleCronRutrackerParseAllTask(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	textRes, err := s.RutrackerParser.ParseAllTask(cronCtx(r), parseBool(r.URL.Query().Get("force")))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, "")})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "text": textRes})
}

func (s *Server) handleCronRutrackerParseLatest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	textRes, err := s.RutrackerParser.ParseLatest(cronCtx(r), parseOptionalInt(r.URL.Query(), "pages", 5))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, "")})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "text": textRes})
}

func (s *Server) handleCronKorsarsParse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	res, err := s.KorsarsParser.Parse(cronCtx(r), parseOptionalInt(r.URL.Query(), "page", 0))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, res.Status)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": res.Status, "fetched": res.Fetched, "added": res.Added, "updated": res.Updated, "skipped": res.Skipped, "duplicates": res.Duplicates, "failed": res.Failed, "by_category": res.PerCategory, "text": fmt.Sprintf("fetched=%d +%d ~%d =%d dup=%d failed=%d", res.Fetched, res.Added, res.Updated, res.Skipped, res.Duplicates, res.Failed)})
}

func (s *Server) handleCronKorsarsUpdateTasksParse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	res, err := s.KorsarsParser.UpdateTasksParse(cronCtx(r))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, "")})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "tasks": res})
}

func (s *Server) handleCronKorsarsParseAllTask(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	textRes, err := s.KorsarsParser.ParseAllTask(cronCtx(r), parseBool(r.URL.Query().Get("force")))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, "")})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "text": textRes})
}

func (s *Server) handleCronKorsarsParseLatest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	textRes, err := s.KorsarsParser.ParseLatest(cronCtx(r), parseOptionalInt(r.URL.Query(), "pages", 5))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, "")})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "text": textRes})
}

func (s *Server) handleCronUltradoxParse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	res, err := s.UltradoxParser.Parse(cronCtx(r), parseOptionalInt(r.URL.Query(), "page", 0))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, res.Status)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": res.Status, "fetched": res.Fetched, "added": res.Added, "updated": res.Updated, "skipped": res.Skipped, "failed": res.Failed, "by_category": res.PerCategory, "text": fmt.Sprintf("fetched=%d +%d ~%d =%d failed=%d", res.Fetched, res.Added, res.Updated, res.Skipped, res.Failed)})
}

func (s *Server) handleCronUltradoxUpdateTasksParse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	res, err := s.UltradoxParser.UpdateTasksParse(cronCtx(r))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, "")})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "tasks": res})
}

func (s *Server) handleCronUltradoxParseAllTask(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	textRes, err := s.UltradoxParser.ParseAllTask(cronCtx(r), parseBool(r.URL.Query().Get("force")))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, "")})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "text": textRes})
}

func (s *Server) handleCronUltradoxParseLatest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	textRes, err := s.UltradoxParser.ParseLatest(cronCtx(r), parseOptionalInt(r.URL.Query(), "pages", 5))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, "")})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "text": textRes})
}

func (s *Server) handleCronKinozalParse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	res, err := s.KinozalParser.Parse(cronCtx(r), parseOptionalInt(r.URL.Query(), "page", 0))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, res.Status)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": res.Status, "fetched": res.Fetched, "added": res.Added, "updated": res.Updated, "skipped": res.Skipped, "failed": res.Failed, "by_category": res.PerCategory, "text": fmt.Sprintf("fetched=%d +%d ~%d =%d failed=%d", res.Fetched, res.Added, res.Updated, res.Skipped, res.Failed)})
}

func (s *Server) handleCronKinozalUpdateTasksParse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	res, err := s.KinozalParser.UpdateTasksParse(cronCtx(r))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, "")})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "tasks": res})
}

func (s *Server) handleCronKinozalParseAllTask(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	textRes, err := s.KinozalParser.ParseAllTask(cronCtx(r), parseBool(r.URL.Query().Get("force")))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, "")})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "text": textRes})
}

func (s *Server) handleCronKinozalParseLatest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	textRes, err := s.KinozalParser.ParseLatest(cronCtx(r), parseOptionalInt(r.URL.Query(), "pages", 100))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, "")})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "text": textRes})
}

// cronErrorStatus derives the status a failed cron run reports.
//
// Two problems it fixes. Parsers initialise their ParseResult to Status "ok" and
// most return that same value alongside an error, so the JSON carried
// `"status":"ok"` next to an `"error"` — HTTP 500 said one thing and the field a
// monitor reads said the opposite. And the handlers that take a plain
// (string, error) result emitted no status at all on failure.
//
// Authorization failures are recognised from the error rather than from whatever
// each parser left in its result struct, so every one of them reports
// core.StatusWorkLogin with HTTP 500 — where three spellings and two HTTP codes
// used to coexist. Any other status a parser sets deliberately on the failure
// path ("cf-challenge", "canceled", …) passes through untouched.
func cronErrorStatus(err error, status string) string {
	if errors.Is(err, core.ErrNotAuthorized) {
		return core.StatusWorkLogin
	}
	switch strings.TrimSpace(status) {
	case "", "ok":
		return "error"
	}
	return status
}

func (s *Server) handleCronTolokaParse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	res, err := s.TolokaParser.Parse(cronCtx(r), parseOptionalInt(r.URL.Query(), "page", 0))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, res.Status)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": res.Status, "fetched": res.Fetched, "added": res.Added, "updated": res.Updated, "skipped": res.Skipped, "failed": res.Failed, "by_category": res.PerCategory, "text": fmt.Sprintf("fetched=%d +%d ~%d =%d failed=%d", res.Fetched, res.Added, res.Updated, res.Skipped, res.Failed)})
}

func (s *Server) handleCronTolokaUpdateTasksParse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	res, err := s.TolokaParser.UpdateTasksParse(cronCtx(r))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, "")})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "tasks": res})
}

func (s *Server) handleCronTolokaParseAllTask(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	textRes, err := s.TolokaParser.ParseAllTask(cronCtx(r), parseBool(r.URL.Query().Get("force")))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, "")})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "text": textRes})
}

func (s *Server) handleCronTolokaParseLatest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	textRes, err := s.TolokaParser.ParseLatest(cronCtx(r), parseOptionalInt(r.URL.Query(), "pages", 5))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, "")})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "text": textRes})
}

func (s *Server) handleCronSelezenParse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	q := r.URL.Query()
	res, err := s.SelezenParser.Parse(cronCtx(r), parseOptionalInt(q, "parseFrom", 0), parseOptionalInt(q, "parseTo", 0))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, res.Status)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": res.Status, "parsed": res.Parsed, "added": res.Added, "updated": res.Updated, "skipped": res.Skipped, "failed": res.Failed, "text": fmt.Sprintf("parsed=%d +%d ~%d =%d failed=%d", res.Parsed, res.Added, res.Updated, res.Skipped, res.Failed)})
}

func (s *Server) handleCronSelezenUpdateTasksParse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	res, err := s.SelezenParser.UpdateTasksParse(cronCtx(r))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, "")})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "tasks": res})
}

func (s *Server) handleCronSelezenParseAllTask(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	text, err := s.SelezenParser.ParseAllTask(cronCtx(r), parseBool(r.URL.Query().Get("force")))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, "")})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": text})
}

func (s *Server) handleCronSelezenParseLatest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	text, err := s.SelezenParser.ParseLatest(cronCtx(r), parseOptionalInt(r.URL.Query(), "pages", 5))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, "")})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": text})
}

func (s *Server) handleCronAnistarParse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	lp := parseOptionalInt(r.URL.Query(), "limit_page", 0)
	if lp == 0 {
		lp = parseOptionalInt(r.URL.Query(), "limitPage", 0)
	}
	res, err := s.AnistarParser.Parse(cronCtx(r), lp)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, res.Status)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": res.Status, "fetched": res.Fetched, "added": res.Added, "updated": res.Updated, "skipped": res.Skipped, "failed": res.Failed, "text": fmt.Sprintf("fetched=%d +%d ~%d =%d failed=%d", res.Fetched, res.Added, res.Updated, res.Skipped, res.Failed)})
}

func (s *Server) handleCronAnifilmParse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	fullparse := parseBool(r.URL.Query().Get("fullparse"))
	res, err := s.AnifilmParser.Parse(cronCtx(r), fullparse)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, res.Status)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": res.Status, "fetched": res.Fetched, "added": res.Added, "updated": res.Updated, "skipped": res.Skipped, "failed": res.Failed, "text": fmt.Sprintf("fetched=%d +%d ~%d =%d failed=%d", res.Fetched, res.Added, res.Updated, res.Skipped, res.Failed)})
}

func (s *Server) handleCronLeproductionParse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	res, err := s.LeproductionParser.Parse(cronCtx(r), parseOptionalInt(r.URL.Query(), "limit_page", 0))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, res.Status)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": res.Status, "fetched": res.Fetched, "added": res.Added, "updated": res.Updated, "skipped": res.Skipped, "failed": res.Failed, "text": fmt.Sprintf("fetched=%d +%d ~%d =%d failed=%d", res.Fetched, res.Added, res.Updated, res.Skipped, res.Failed)})
}

func (s *Server) handleCronViruseprojectParse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	res, err := s.ViruseprojectParser.Parse(cronCtx(r), parseOptionalInt(r.URL.Query(), "limit_page", 1))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, res.Status)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": res.Status, "fetched": res.Fetched, "added": res.Added, "updated": res.Updated, "skipped": res.Skipped, "failed": res.Failed, "text": fmt.Sprintf("fetched=%d +%d ~%d =%d failed=%d", res.Fetched, res.Added, res.Updated, res.Skipped, res.Failed)})
}

func (s *Server) handleCronRudubParse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	res, err := s.RudubParser.Parse(cronCtx(r), parseOptionalInt(r.URL.Query(), "limit_page", 10))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, res.Status)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": res.Status, "fetched": res.Fetched, "added": res.Added, "updated": res.Updated, "skipped": res.Skipped, "failed": res.Failed, "text": fmt.Sprintf("fetched=%d +%d ~%d =%d failed=%d", res.Fetched, res.Added, res.Updated, res.Skipped, res.Failed)})
}

// SetScheduler wires the in-process scheduler so /admin/scheduler can report it.
func (s *Server) SetScheduler(sched interface{ Jobs() []map[string]any }) {
	s.scheduler = sched
}

// handleAdminScheduler reads and writes the schedule file.
//
// It works whether or not the in-process scheduler is running: the file is the
// schedule either way, and the point of the editor is to be able to set one up
// before turning the scheduler on. When it *is* running, per-job counters are
// merged in so the page can show what has actually fired.
func (s *Server) handleAdminScheduler(w http.ResponseWriter, r *http.Request) {
	if !s.isLocalOrAuthed(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{"badip": true})
		return
	}
	switch r.Method {
	case http.MethodGet:
		s.schedulerGet(w)
	case http.MethodPost:
		s.schedulerSave(w, r)
	default:
		w.Header().Set("Allow", "GET, POST")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "GET or POST only"})
	}
}

// schedulerEnabled reports whether the in-process scheduler is actually firing.
// It reads the live config, which is the same thing the scheduler consults on
// each tick, so the page can never claim something the process is not doing.
func (s *Server) schedulerEnabled() bool { return s.GetConfig().Scheduler }

// schedulerFilePath is where the schedule lives, defaulting to the same file
// system cron would read.
func (s *Server) schedulerFilePath() string {
	if p := strings.TrimSpace(s.GetConfig().SchedulerFile); p != "" {
		return p
	}
	return "crontab"
}

func (s *Server) schedulerGet(w http.ResponseWriter) {
	path := s.schedulerFilePath()
	entries, warnings, err := background.ReadCrontabFile(path)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": false, "enabled": s.schedulerEnabled(), "path": path,
			"error": err.Error(), "entries": []any{},
		})
		return
	}

	// Counters live in the running scheduler, keyed the same way it keys its
	// own jobs. With the scheduler off this is simply empty.
	counters := map[string]map[string]any{}
	if s.scheduler != nil && s.schedulerEnabled() {
		for _, j := range s.scheduler.Jobs() {
			counters[asString(j["spec"])+"\x00"+asString(j["url"])] = j
		}
	}

	now := time.Now()
	out := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		row := map[string]any{"line": e.Line, "kind": e.Kind}
		if e.Kind != "job" {
			row["text"] = e.Text
			out = append(out, row)
			continue
		}
		row["spec"] = e.Spec
		row["url"] = e.URL
		row["flags"] = e.Flags
		row["disabled"] = e.Disabled
		if !e.Disabled {
			if next := background.NextRun(e.Spec, now); !next.IsZero() {
				row["nextRun"] = next.Format(time.RFC3339)
			}
		}
		if c, ok := counters[strings.Join(strings.Fields(e.Spec), " ")+"\x00"+e.URL]; ok {
			row["runs"], row["skipped"], row["running"] = c["runs"], c["skipped"], c["running"]
		}
		out = append(out, row)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "enabled": s.schedulerEnabled(), "path": path,
		"entries": out, "warnings": warnings,
	})
}

func (s *Server) schedulerSave(w http.ResponseWriter, r *http.Request) {
	defer r.Body.Close()
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	var payload struct {
		Entries []background.CrontabEntry `json:"entries"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid JSON: " + err.Error()})
		return
	}
	if len(payload.Entries) == 0 {
		// An empty file would silently disable every job. If that is really
		// wanted, the jobs can be toggled off individually and stay visible.
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok": false, "error": "refusing to write an empty schedule; disable jobs individually instead"})
		return
	}
	if errs := background.ValidateCrontabEntries(payload.Entries); len(errs) > 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": strings.Join(errs, "; "), "errors": errs})
		return
	}
	path := s.schedulerFilePath()
	if err := background.WriteCrontabEntries(path, payload.Entries); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	// The running scheduler re-reads on mtime change, so nothing else is
	// needed here; saying so keeps the UI from implying a restart.
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": path, "applied": s.schedulerEnabled()})
}

func (s *Server) handleCronSubsPleaseParse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	res, err := s.SubsPleaseParser.Parse(cronCtx(r), parseOptionalInt(r.URL.Query(), "pages", 2))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, res.Status)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": res.Status, "fetched": res.Fetched, "added": res.Added, "updated": res.Updated, "skipped": res.Skipped, "failed": res.Failed, "text": fmt.Sprintf("fetched=%d +%d ~%d =%d failed=%d", res.Fetched, res.Added, res.Updated, res.Skipped, res.Failed)})
}

func (s *Server) handleCronSubsPleaseParseShows(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	reset := strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("reset")), "true")
	res, err := s.SubsPleaseParser.ParseShows(cronCtx(r), parseOptionalInt(r.URL.Query(), "limit", 50), reset)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, res.Status)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": res.Status, "fetched": res.Fetched, "added": res.Added, "updated": res.Updated, "skipped": res.Skipped, "failed": res.Failed, "text": fmt.Sprintf("fetched=%d +%d ~%d =%d failed=%d", res.Fetched, res.Added, res.Updated, res.Skipped, res.Failed)})
}

func (s *Server) handleCronAnibelkaParse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	res, err := s.AnibelkaParser.Parse(cronCtx(r), parseOptionalInt(r.URL.Query(), "page", 0))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, res.Status)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": res.Status, "fetched": res.Fetched, "added": res.Added, "updated": res.Updated, "skipped": res.Skipped, "failed": res.Failed, "text": fmt.Sprintf("fetched=%d +%d ~%d =%d failed=%d", res.Fetched, res.Added, res.Updated, res.Skipped, res.Failed)})
}

func (s *Server) handleCronAnibelkaUpdateTasksParse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	tasks, err := s.AnibelkaParser.UpdateTasksParse(cronCtx(r))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, "")})
		return
	}
	total := 0
	for _, list := range tasks {
		total += len(list)
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "sections": len(tasks), "pages": total})
}

func (s *Server) handleCronAnibelkaParseAllTask(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	res, err := s.AnibelkaParser.ParseAllTask(cronCtx(r), parseBool(r.URL.Query().Get("force")))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, "")})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": res})
}

func (s *Server) handleCronAnibelkaParseLatest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	res, err := s.AnibelkaParser.ParseLatest(cronCtx(r), parseOptionalInt(r.URL.Query(), "pages", 1))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, "")})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": res})
}

func (s *Server) handleCronMazepaParse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	res, err := s.MazepaParser.Parse(cronCtx(r))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, res.Status)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": res.Status, "fetched": res.Fetched, "added": res.Added, "updated": res.Updated, "skipped": res.Skipped, "failed": res.Failed, "text": fmt.Sprintf("fetched=%d +%d ~%d =%d failed=%d", res.Fetched, res.Added, res.Updated, res.Skipped, res.Failed)})
}

func (s *Server) handleCronMazepaUpdateTasksParse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	res, err := s.MazepaParser.UpdateTasksParse(cronCtx(r))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, "")})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "tasks": res})
}

func (s *Server) handleCronMazepaParseAllTask(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	text, err := s.MazepaParser.ParseAllTask(cronCtx(r), parseBool(r.URL.Query().Get("force")))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, "")})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": text})
}

func (s *Server) handleCronMazepaParseLatest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	text, err := s.MazepaParser.ParseLatest(cronCtx(r), parseOptionalInt(r.URL.Query(), "pages", 5))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, "")})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": text})
}

func (s *Server) buildResults(items []storage.TorrentDetails, rqnum bool) []map[string]any {
	out := make([]map[string]any, 0, len(items))
	for _, src := range items {
		t := s.enrichTorrentWithTracks(cloneMap(src))
		category, categoryDesc := categories(t)
		result := map[string]any{
			"Tracker":      t["trackerName"],
			"Details":      normalizeDetailURL(t["url"]),
			"Title":        t["title"],
			"Size":         parseSize(t),
			"PublishDate":  t["createTime"],
			"Category":     category,
			"CategoryDesc": categoryDesc,
			"Seeders":      asInt(t["sid"]),
			"Peers":        asInt(t["pir"]),
			"MagnetUri":    t["magnet"],
			"languages":    nullableField(rqnum, t["languages"]),
			"ffprobe":      nullableField(rqnum, t["ffprobe"]),
			"info":         nil,
		}
		if !rqnum {
			result["info"] = map[string]any{
				"name":         t["name"],
				"originalname": t["originalname"],
				"sizeName":     t["sizeName"],
				"relased":      asInt(t["relased"]),
				"videotype":    asString(t["videotype"]),
				"quality":      asInt(t["quality"]),
				"voices":       emptyToNil(t["voices"]),
				"seasons":      emptyToNil(t["seasons"]),
				"types":        t["types"],
			}
		}
		out = append(out, result)
	}
	return out
}

func categories(t storage.TorrentDetails) ([]int, string) {
	var types []string
	switch v := t["types"].(type) {
	case []any:
		for _, it := range v {
			types = append(types, asString(it))
		}
	case []string:
		types = append(types, v...)
	}
	set := map[int]struct{}{}
	desc := ""
	for _, raw := range types {
		switch raw {
		case "movie":
			desc = "Movies"
			set[2000] = struct{}{}
		case "serial":
			desc = "TV"
			set[5000] = struct{}{}
		case "documovie", "docuserial":
			desc = "TV/Documentary"
			set[5080] = struct{}{}
		case "tvshow":
			desc = "TV/Foreign"
			set[5020] = struct{}{}
			set[2010] = struct{}{}
		case "anime":
			desc = "TV/Anime"
			set[5070] = struct{}{}
		}
	}
	out := make([]int, 0, len(set))
	for v := range set {
		out = append(out, v)
	}
	return out, desc
}
func defaultString(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}

func parseSize(t storage.TorrentDetails) float64 {
	switch v := t["size"].(type) {
	case int64:
		return float64(v)
	case float64:
		return v
	case json.Number:
		f, _ := v.Float64()
		return f
	}
	return 0
}
func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
func (s *Server) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Recovery: не даём панике убить весь процесс
		defer func() {
			if err := recover(); err != nil {
				log.Printf("PANIC [%s %s]: %v\n%s", r.Method, r.URL.Path, err, debug.Stack())
				if !headerWritten(w) {
					http.Error(w, `{"error":"internal server error"}`, http.StatusInternalServerError)
				}
			}
		}()

		// Case-insensitive маршрутизация для API-путей
		lowerPath := strings.ToLower(r.URL.Path)
		if lowerPath != r.URL.Path {
			r.URL.Path = lowerPath
		}

		setSecurityHeaders(w)
		cfg := s.GetConfig()
		clientIP := s.clientIP(r)
		fromLocal := isLocalOrPrivate(clientIP)
		path := r.URL.Path
		s.setCommonCORSHeaders(w, r, cfg)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		// /cron/*, /dev/*, /debug/*, /jsondb/*: только по сессии, devkey или
		// apikey — локальность IP аутентификацией не считается. Явный
		// allow_unauthenticated_local возвращает legacy-доступ из private сетей
		// (например, crontab на самом хосте без ключей).
		if isLocalSurfacePath(path) && !s.authorizedForLocalSurface(r, cfg, fromLocal) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
			return
		}
		// /admin/* при выключенном входе остаётся локальным, как раньше.
		if isAdminPath(path) && !s.authEnabled() && !fromLocal {
			writeJSON(w, http.StatusForbidden, map[string]any{"badip": true})
			return
		}
		// Сессия администратора панели заменяет apikey: вошедшему в панель
		// ключ в интерфейсе вводить негде и незачем.
		if cfg.APIKey != "" && !isPathWhitelisted(path) && !isLocalSurfacePath(path) && !s.authSessionValid(r) {
			key := getAPIKey(r)
			if key == "" || subtle.ConstantTimeCompare([]byte(key), []byte(cfg.APIKey)) != 1 {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
		}
		// Вход в панель: одна учётная запись, администратор (auth.go).
		// Протокол Lampa, Torznab, /health, /version, /sync, /cron и статика
		// перечислены в authPublicPath — им логин не нужен.
		if s.authProtected(path) {
			if !s.authSessionValid(r) {
				if authWantsHTML(r) {
					http.Redirect(w, r, "/login?next="+urlQueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
				} else {
					writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
				}
				return
			}
			// Пароль по умолчанию (admin/admin): пока его не сменили, пускаем
			// только сам обработчик смены и выход.
			if s.authCredsNow().MustChg && path != "/admin/auth/password" && path != "/logout" {
				if authWantsHTML(r) {
					http.Redirect(w, r, "/login?change=1", http.StatusSeeOther)
				} else {
					writeJSON(w, http.StatusForbidden, map[string]any{"error": "password_change_required"})
				}
				return
			}
		}
		if cfg.LogRequests {
			rec := &accessLogWriter{ResponseWriter: w}
			start := time.Now()
			logRemote := strings.TrimSpace(r.RemoteAddr)
			if clientIP != nil {
				logRemote = clientIP.String()
			}
			next.ServeHTTP(rec, r)
			log.Printf("access: %s \"%s %s?%s\" %d %s", logRemote, r.Method, r.URL.Path,
				truncateQuery(r.URL.RawQuery), rec.status(), time.Since(start).Round(time.Millisecond))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// accessLogWriter records the status code for the opt-in request log
// (`logrequests: true`). It exists because a client that gets the wrong answer
// — a 404 from a path the plugin built differently, a 401 from a key the
// server never asked for — is otherwise invisible: the process log only shows
// what the parsers did, not what the callers asked for.
type accessLogWriter struct {
	http.ResponseWriter
	code int
}

func (w *accessLogWriter) WriteHeader(code int) {
	if w.code == 0 {
		w.code = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *accessLogWriter) Write(b []byte) (int, error) {
	if w.code == 0 {
		w.code = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

// status reports the code actually sent; a handler that wrote no header at all
// still answered 200 by the time net/http closed the response.
func (w *accessLogWriter) status() int {
	if w.code == 0 {
		return http.StatusOK
	}
	return w.code
}

func truncateQuery(q string) string {
	const max = 300
	if len(q) > max {
		return q[:max] + "…"
	}
	return q
}

// handleMemStats reports key runtime memory stats as JSON. Handy for charting
// RSS/heap growth without running a full pprof capture.
func handleMemStats(w http.ResponseWriter, r *http.Request) {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	out := map[string]any{
		"alloc_mb":          m.Alloc / 1024 / 1024,
		"total_alloc_mb":    m.TotalAlloc / 1024 / 1024,
		"sys_mb":            m.Sys / 1024 / 1024,
		"heap_alloc_mb":     m.HeapAlloc / 1024 / 1024,
		"heap_sys_mb":       m.HeapSys / 1024 / 1024,
		"heap_idle_mb":      m.HeapIdle / 1024 / 1024,
		"heap_inuse_mb":     m.HeapInuse / 1024 / 1024,
		"heap_released_mb":  m.HeapReleased / 1024 / 1024,
		"heap_objects":      m.HeapObjects,
		"stack_inuse_mb":    m.StackInuse / 1024 / 1024,
		"mspan_inuse_mb":    m.MSpanInuse / 1024 / 1024,
		"mcache_inuse":      m.MCacheInuse,
		"gc_count":          m.NumGC,
		"gc_pause_ms_total": m.PauseTotalNs / 1_000_000,
		"goroutines":        runtime.NumGoroutine(),
		"next_gc_mb":        m.NextGC / 1024 / 1024,
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

// handleFreeOSMem forces the runtime to return unused heap memory to the OS.
// Use when RSS lags behind heap_inuse and you want immediate reclaim. Heavy
// (blocks GC), so don't call on a hot path.
func handleFreeOSMem(w http.ResponseWriter, r *http.Request) {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	debug.FreeOSMemory()
	runtime.ReadMemStats(&after)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"heap_released_before_mb": before.HeapReleased / 1024 / 1024,
		"heap_released_after_mb":  after.HeapReleased / 1024 / 1024,
		"heap_idle_before_mb":     before.HeapIdle / 1024 / 1024,
		"heap_idle_after_mb":      after.HeapIdle / 1024 / 1024,
	})
}

// headerWritten проверяет, был ли уже записан заголовок ответа (best-effort).
func headerWritten(w http.ResponseWriter) bool {
	// Если Content-Type уже установлен, скорее всего заголовок был записан
	return w.Header().Get("Content-Type") != ""
}

// setSecurityHeaders добавляет базовые браузерные ограничения ко всем ответам.
func setSecurityHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "SAMEORIGIN")
	h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
}

// setCommonCORSHeaders разрешает cross-origin только явно перечисленным
// источнику из allowed_origins. Пустой список = same-origin only; wildcard и
// Access-Control-Allow-Private-Network не выдаются никогда.
func (s *Server) setCommonCORSHeaders(w http.ResponseWriter, r *http.Request, cfg app.Config) {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return
	}
	allowed := false
	for _, o := range cfg.AllowedOrigins {
		o = strings.TrimSpace(o)
		if o != "" && strings.EqualFold(o, origin) {
			allowed = true
			break
		}
	}
	if !allowed {
		return
	}
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", origin)
	h.Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Api-Key, x-api-key")
	h.Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
	h.Add("Vary", "Origin")
}

func isLocalOnlyPath(path string) bool {
	lp := strings.ToLower(path)
	return isLocalSurfacePath(lp) || isAdminPath(lp)
}

func isAdminPath(path string) bool {
	lp := strings.ToLower(path)
	return lp == "/admin" || strings.HasPrefix(lp, "/admin/")
}

// isLocalSurfacePath — служебные/отладочные маршруты, которые не должны
// открываться одной лишь «локальностью» IP.
func isLocalSurfacePath(path string) bool {
	lp := strings.ToLower(path)
	return strings.HasPrefix(lp, "/cron/") || lp == "/jsondb" || strings.HasPrefix(lp, "/jsondb/") ||
		strings.HasPrefix(lp, "/dev/") || strings.HasPrefix(lp, "/debug/")
}

// authorizedForLocalSurface: сессия администратора, devkey или apikey; либо
// явный legacy-флаг allow_unauthenticated_local для локального клиента.
func (s *Server) authorizedForLocalSurface(r *http.Request, cfg app.Config, fromLocal bool) bool {
	if cfg.AllowUnauthenticatedLocal && fromLocal {
		return true
	}
	if s.authSessionValid(r) {
		return true
	}
	if cfg.DevKey != "" && devKeyMatches(r, cfg.DevKey) {
		return true
	}
	return cfg.APIKey != "" && apiKeyMatches(r, cfg.APIKey)
}

func apiKeyMatches(r *http.Request, key string) bool {
	got := getAPIKey(r)
	return got != "" && subtle.ConstantTimeCompare([]byte(got), []byte(key)) == 1
}

// canAccessLocalEndpoint — проверка для обработчиков /dev/*: middleware уже
// отсекает неавторизованных, а прямой вызов должен принимать те же
// credentials (сессия/devkey/apikey) либо явный allow_unauthenticated_local
// для локального адреса.
func (s *Server) canAccessLocalEndpoint(r *http.Request) bool {
	cfg := s.GetConfig()
	return s.authorizedForLocalSurface(r, cfg, s.isLocalRequest(r))
}
func isPathWhitelisted(path string) bool {
	switch path {
	case "/", "/stats", "/stats/", "/settings", "/settings/", "/health", "/version", "/lastupdatedb", "/api/v1.0/conf":
		return true
	case "/login", "/logout", "/auth/status", "/admin/auth/password":
		// Вход в панель и смена пароля: ключ здесь не спросишь — форма входа
		// его не знает. Сами обработчики закрыты проверкой пароля/сессии.
		return true
	case "/docs", "/docs/":
		// The documentation is static text embedded in the binary: it carries
		// no torrents and no configuration, so it needs no key, and a reader
		// who has not entered one yet has nowhere to read the address of the
		// API from.
		return true
	}
	// Статика (иконки, стили, manifest) нужна форме входа, которая открывается
	// до ввода ключа.
	if strings.HasPrefix(path, "/img/") || strings.HasPrefix(path, "/assets/") || path == "/manifest.json" {
		return true
	}
	// The documentation page fetches its text from these two.
	return strings.HasPrefix(path, "/sync/") || strings.HasPrefix(path, "/api/v1.0/docs")
}
func firstQueryURL(v url.Values, keys ...string) string {
	for _, key := range keys {
		if s := strings.TrimSpace(v.Get(key)); s != "" {
			return s
		}
	}
	return ""
}

func getAPIKey(r *http.Request) string {
	if v := r.URL.Query().Get("apikey"); v != "" {
		return v
	}
	if v := strings.TrimSpace(r.Header.Get("X-Api-Key")); v != "" {
		return v
	}
	if v := strings.TrimSpace(r.Header.Get("Authorization")); strings.HasPrefix(strings.ToLower(v), "bearer ") {
		return strings.TrimSpace(v[7:])
	}
	return ""
}
func devKeyMatches(r *http.Request, key string) bool {
	if v := strings.TrimSpace(r.Header.Get("X-Dev-Key")); v != "" {
		return subtle.ConstantTimeCompare([]byte(v), []byte(key)) == 1
	}
	if v := r.URL.Query().Get("devkey"); v != "" {
		return subtle.ConstantTimeCompare([]byte(v), []byte(key)) == 1
	}
	return false
}
func parseRemoteIP(remoteAddr string) net.IP {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	return net.ParseIP(host)
}
func isLocalOrPrivate(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
}

// normalizeIP сводит IPv4-mapped IPv6 к IPv4, чтобы сравнения с CIDR работали.
func normalizeIP(ip net.IP) net.IP {
	if ip == nil {
		return nil
	}
	if v4 := ip.To4(); v4 != nil {
		return v4
	}
	return ip
}

// isTrustedProxy — входит ли адрес непосредственного пира (RemoteAddr) в
// настроенный trusted_proxies (IP или CIDR).
func (s *Server) isTrustedProxy(ip net.IP) bool {
	if ip == nil {
		return false
	}
	return ipInTrustedProxies(normalizeIP(ip), s.GetConfig().TrustedProxies)
}

func ipInTrustedProxies(ip net.IP, entries []string) bool {
	if ip == nil {
		return false
	}
	for _, raw := range entries {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}
		if _, network, err := net.ParseCIDR(entry); err == nil {
			if network.Contains(ip) {
				return true
			}
			continue
		}
		if p := net.ParseIP(entry); p != nil && normalizeIP(p).Equal(ip) {
			return true
		}
	}
	return false
}

func parseForwardedIP(raw string) net.IP {
	v := strings.TrimSpace(raw)
	if v == "" {
		return nil
	}
	if ip := net.ParseIP(v); ip != nil {
		return normalizeIP(ip)
	}
	if host, _, err := net.SplitHostPort(v); err == nil {
		if ip := net.ParseIP(strings.Trim(host, "[]")); ip != nil {
			return normalizeIP(ip)
		}
	}
	return nil
}

// clientIP возвращает адрес реального клиента. X-Forwarded-For/X-Real-IP
// учитываются только когда непосредственный пир — доверенный прокси; в
// цепочке пропускаются справа доверенные прокси, первым недоверенным и есть
// клиент.
func (s *Server) clientIP(r *http.Request) net.IP {
	peer := parseRemoteIP(r.RemoteAddr)
	if !s.isTrustedProxy(peer) {
		return normalizeIP(peer)
	}
	var hops []net.IP
	for _, header := range r.Header.Values("X-Forwarded-For") {
		for _, part := range strings.Split(header, ",") {
			if ip := parseForwardedIP(part); ip != nil {
				hops = append(hops, ip)
			}
		}
	}
	for i := len(hops) - 1; i >= 0; i-- {
		if !s.isTrustedProxy(hops[i]) {
			return hops[i]
		}
	}
	if len(hops) > 0 {
		return hops[0]
	}
	if ip := parseForwardedIP(r.Header.Get("X-Real-IP")); ip != nil {
		return ip
	}
	return normalizeIP(peer)
}
func atoi(v string) int { n, _ := strconv.Atoi(strings.TrimSpace(v)); return n }
func parseBool(v string) bool {
	b, _ := strconv.ParseBool(v)
	return b
}
func parseOptionalInt(q url.Values, key string, def int) int {
	if v := q.Get(key); v != "" {
		return atoi(v)
	}
	return def
}
func firstCategoryValue(q url.Values) string {
	for key, vals := range q {
		if strings.HasPrefix(key, "category") && len(vals) > 0 {
			return vals[0]
		}
	}
	return ""
}
func (s *Server) handleCronNNMClubParse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	res, err := s.NNMClubParser.Parse(cronCtx(r), parseOptionalInt(r.URL.Query(), "page", 0))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, res.Status)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": res.Status, "fetched": res.Fetched, "added": res.Added, "updated": res.Updated, "skipped": res.Skipped, "failed": res.Failed})
}

func (s *Server) handleCronNNMClubUpdateTasksParse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	res, err := s.NNMClubParser.UpdateTasksParse(cronCtx(r))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, "")})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "tasks": res})
}

func (s *Server) handleCronNNMClubParseAllTask(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	text, err := s.NNMClubParser.ParseAllTask(cronCtx(r), parseBool(r.URL.Query().Get("force")))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, "")})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": text})
}

func (s *Server) handleCronNNMClubParseLatest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	text, err := s.NNMClubParser.ParseLatest(cronCtx(r), parseOptionalInt(r.URL.Query(), "pages", 5))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, "")})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": text})
}

func normalizeDetailURL(v any) any {
	s := asString(v)
	if strings.HasPrefix(s, "http") {
		return s
	}
	return nil
}
func nullableField(rqnum bool, v any) any {
	if rqnum {
		return nil
	}
	return emptyToNil(v)
}
func emptyToNil(v any) any {
	switch x := v.(type) {
	case nil:
		return nil
	case []any:
		if len(x) == 0 {
			return nil
		}
	case []string:
		if len(x) == 0 {
			return nil
		}
	case []int:
		if len(x) == 0 {
			return nil
		}
	}
	return v
}
func asString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}
func asInt(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case json.Number:
		i, _ := n.Int64()
		return int(i)
	case int:
		return n
	}
	return 0
}

func (s *Server) handleCronLostfilmParse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	res, err := s.LostfilmParser.Parse(cronCtx(r))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, res.Status)})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleCronLostfilmParsePages(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	q := r.URL.Query()
	res, err := s.LostfilmParser.ParsePages(cronCtx(r), parseOptionalInt(q, "pageFrom", 1), parseOptionalInt(q, "pageTo", 1))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, res.Status)})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleCronLostfilmParseSeasonPacks(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	textRes, err := s.LostfilmParser.ParseSeasonPacks(cronCtx(r), r.URL.Query().Get("series"))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, "")})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": textRes})
}

func (s *Server) handleCronLostfilmVerifyPage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	items, status, err := s.LostfilmParser.VerifyPage(cronCtx(r), r.URL.Query().Get("series"))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": cronErrorStatus(err, "")})
		return
	}
	if status != "ok" {
		writeJSON(w, http.StatusOK, map[string]any{"error": status})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "count": len(items), "items": items})
}

func (s *Server) handleCronLostfilmStats(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, s.LostfilmParser.Stats())
}
