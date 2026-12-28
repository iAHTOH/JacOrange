package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"jacorange/app"
	"jacorange/background"
	"jacorange/core"
	"jacorange/pgdb"
	"jacorange/server"
	"jacorange/storage"
	"jacorange/tracks"
)

func setupLog(logDir string) (*os.File, error) {
	name := time.Now().Format("2006-01-02") + ".log"
	fp := filepath.Join(logDir, name)
	f, err := os.OpenFile(fp, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, fmt.Errorf("open log file %s: %w", fp, err)
	}
	// Write to both stdout and file
	mw := io.MultiWriter(os.Stdout, f)
	log.SetOutput(mw)
	log.SetFlags(log.LstdFlags)
	return f, nil
}

func cleanOldLogs(logDir string, keepDays int) {
	cutoff := time.Now().AddDate(0, 0, -keepDays)
	entries, err := os.ReadDir(logDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(logDir, e.Name()))
		}
	}
}

func main() {
	if code := run(); code != 0 {
		os.Exit(code)
	}
}

func run() int {
	cfg, err := app.LoadConfig("init.yaml")
	if err != nil {
		log.Printf("config: %v", err)
		return 1
	}
	_ = os.MkdirAll(filepath.Join("Data", "temp"), 0o755)
	_ = os.MkdirAll(filepath.Join("Data", "log"), 0o755)
	_ = os.MkdirAll(filepath.Join("Data", "tracks"), 0o755)

	// Memory limits
	gcpct := cfg.GCPercent
	if gcpct <= 0 {
		gcpct = 50
	}
	debug.SetGCPercent(gcpct)
	if cfg.MemLimitMB > 0 {
		debug.SetMemoryLimit(int64(cfg.MemLimitMB) * 1024 * 1024)
		log.Printf("memory: limit=%dMB gc=%d%%", cfg.MemLimitMB, gcpct)
	} else {
		log.Printf("memory: no hard limit, gc=%d%%", gcpct)
	}

	// Log to file + stdout (if log: true in config)
	if cfg.Log {
		logFile, err := setupLog(filepath.Join("Data", "log"))
		if err != nil {
			log.Printf("warning: %v (logging to stdout only)", err)
		} else {
			defer logFile.Close()
		}
		cleanOldLogs(filepath.Join("Data", "log"), 14)
	}

	// External Cloudflare solver (Byparr / FlareSolverr sidecar). There is no
	// embedded browser any more: jacorange only points at the service's /v1 URL.
	// max_concurrent_solves still lives in the retired flaresolverr_go block
	// for existing init.yaml files, so it is honoured as a fallback.
	flareCfg := cfg.FlareSolverr
	if flareCfg.MaxConcurrentSolves == 0 {
		flareCfg.MaxConcurrentSolves = cfg.FlareSolverrGo.MaxConcurrentSolves
	}
	core.InitFlareService(flareCfg)

	// Unified per-domain session store: holds both auth cookies (set by
	// tracker login flows) and flaresolverr/CF challenge sessions in a single
	// JSON file per domain at Data/cookie/<domain>.json. Must be installed
	// before any parser constructors (they read auth cookies on startup) and
	// before NewFetcher rehydrates flare sessions.
	core.SetSessionStoreDir(filepath.Join("Data", "cookie"))

	// Load auto-detected CF domains so a restart doesn't waste a fresh
	// standard request on each known CF-protected site before re-flagging it.
	core.SetCFAutoPersistFile(filepath.Join("Data", "temp", "cf_auto.json"))

	// PostgreSQL is the only storage backend and is mandatory at startup.
	pdb, err := pgdb.Open(cfg, "Data")
	if err != nil {
		log.Printf("storage: PostgreSQL: %v", err)
		return 1
	}
	defer pdb.Close()
	db := pdb
	log.Printf("storage: postgresql")
	// Контекст с отменой для всех фоновых горутин
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var bgWG sync.WaitGroup
	runBG := func(name string, fn func()) {
		bgWG.Add(1)
		go func() {
			defer bgWG.Done()
			fn()
		}()
	}
	runBG("db-background", func() { db.RunBackgroundJobs(ctx) })
	runBG("trackers-cron", func() { background.RunTrackersCron(ctx, db, "Data") })

	tracksDB := tracks.New("Data")
	if err := tracksDB.Load(); err != nil {
		log.Printf("tracks load error: %v", err)
	} else {
		log.Printf("tracks loaded: %d", tracksDB.Count())
	}
	storage.SetFFProbeLookup(func(magnet string, types []string) []storage.FFStreamLite {
		streams, ok := tracksDB.GetByMagnet(magnet, types, true)
		if !ok || len(streams) == 0 {
			return nil
		}
		out := make([]storage.FFStreamLite, 0, len(streams))
		for _, s := range streams {
			lite := storage.FFStreamLite{CodecType: s.CodecType}
			if s.Tags != nil {
				lite.TagsTitle = s.Tags.Title
			}
			out = append(out, lite)
		}
		return out
	})

	var nativeAnalyzer *tracks.NativeAnalyzer
	if cfg.Tracks {
		ffprobePath, err := tracks.EnsureFFprobe("Data")
		if err != nil {
			log.Printf("tracks: %v — tracks analysis disabled", err)
		} else {
			analyzer, err := tracks.NewNativeAnalyzer(ffprobePath)
			if err != nil {
				log.Printf("tracks: failed to start native analyzer, tracks disabled: %v", err)
			} else {
				nativeAnalyzer = analyzer
				manager := tracks.NewManager(cfg, db, tracksDB, "Data", analyzer)
				for i := 1; i <= 5; i++ {
					typetask := i
					runBG("tracks", func() { manager.RunLoop(ctx, typetask) })
				}
			}
		}
	}

	// WWWRoot is an optional disk override for embedded UI assets. When the
	// "wwwroot" directory exists alongside the binary it is preferred per-file
	// (handy for live-editing HTML during dev); otherwise the embedded copy
	// is served and the binary is fully self-contained.
	wwwroot := ""
	if st, err := os.Stat("wwwroot"); err == nil && st.IsDir() {
		wwwroot = "wwwroot"
	}
	srv := server.New(cfg, db, tracksDB, wwwroot)
	srv.SetBaseContext(ctx)

	// P2P-узел (DHT + паук ut_metadata + федерация BEP 44). Требует
	// PostgreSQL: btih-ключ — единственное, чем можно адресовать торрент,
	// которого нет ни на одном трекере. Жизненным циклом узла владеет
	// p2pRunner: он поднимает его здесь и пересобирает на каждом
	// перечитывании конфига — переключатель p2p.enable на странице настроек
	// работает без перезапуска процесса.
	p2pNode := newP2PRunner(ctx, db, srv, log.Printf)
	p2pNode.Apply(cfg)
	// OTA-перезапуск обязан остановить фоновые воркеры и P2P до подмены
	// процесса/пересоздания контейнера.
	srv.SetRestartHook(func() {
		cancel()
		p2pNode.Stop()
	})

	// Config hot-reload: check init.yaml mtime every 10 seconds
	reloader := background.NewConfigReloader("init.yaml", cfg)
	reloader.OnReload(func(newCfg app.Config) {
		srv.UpdateConfig(newCfg)
		p2pNode.Apply(newCfg)
	})
	runBG("config-reload", func() { reloader.Run(ctx) })

	runBG("stats-loop", func() { srv.RunStatsLoop(ctx) })
	// Самообновление (OTA): плановая проверка релизов GitHub и ночная
	// автоустановка. Настройки читаются из конфига на каждом тике, поэтому
	// переключатели в init.yaml и форме настроек применяются без перезапуска.
	runBG("update-loop", func() { srv.RunUpdateLoop(ctx) })
	srv.WarmDBStats(ctx)
	addr := listenAddress(cfg.ListenIP, cfg.ListenPort)

	httpServer := &http.Server{
		Addr:         addr,
		Handler:      srv.Handler(),
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 0, // no limit — cron parsers can run 10+ minutes
		IdleTimeout:  60 * time.Second,
	}

	// Запуск HTTP-сервера в горутине. Ошибку запуска (например, занятый
	// порт) передаём в main через канал вместо log.Fatalf из горутины.
	serveErr := make(chan error, 1)
	go func() {
		log.Printf("jacorange listening on %s", addr)
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			serveErr <- fmt.Errorf("http server: %w", err)
		}
	}()

	// In-process scheduler, when enabled. Started after the listener because
	// it fires its jobs over loopback HTTP — that is what keeps a scheduled
	// run indistinguishable from a curl, including the recordCronRuns
	// middleware that /trackers is built from.
	file := cfg.SchedulerFile
	if strings.TrimSpace(file) == "" {
		file = "crontab"
	}
	// Always constructed, and its loop always runs: whether it fires is read
	// from the live config on every tick, so turning the scheduler on or off
	// in the settings takes effect within a minute rather than at the next
	// restart. The /schedule page reads the same state, so it never claims
	// something the process is not doing.
	sched := background.NewScheduler(file, "http://127.0.0.1:"+strconv.Itoa(cfg.ListenPort),
		func() bool { return srv.GetConfig().Scheduler })
	sched.SetCredentials(
		func() string { return srv.GetConfig().APIKey },
		func() string { return srv.GetConfig().DevKey },
	)
	srv.SetScheduler(sched)
	runBG("scheduler", func() { sched.Run(ctx) })

	// Ожидание сигнала завершения или ошибки запуска HTTP-сервера.
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	exitCode := 0
	select {
	case sig := <-quit:
		log.Printf("received signal %v, shutting down...", sig)
	case err := <-serveErr:
		log.Printf("%v", err)
		exitCode = 1
	}

	// Отмена контекста для фоновых горутин
	cancel()

	// Graceful shutdown HTTP-сервера (15 секунд на завершение текущих запросов)
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer shutdownCancel()

	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		log.Printf("http server shutdown error: %v", err)
	}

	// Wait for the P2P node goroutine (Run waits for routing/spider/fed before
	// Close) and all root-scoped background loops.
	p2pNode.Stop()
	bgWG.Wait()

	// Wait for tracked Server-owned goroutines (stats refresh, live searches)
	// to finish so we don't kill an in-flight write.
	srv.Wait()

	// Stop waiting on the external solver (no local browser to close).
	core.CloseFlareService()

	// Persist pending session/CF-auto state (writes are debounced during runtime).
	core.FlushSessionStore()
	core.FlushCFAuto()

	// Drain buffered parser logs so the last few entries hit disk before exit.
	core.CloseParserLogs()

	// Shutdown native tracks analyzer (close torrent client) after manager
	// loops have stopped.
	if nativeAnalyzer != nil {
		nativeAnalyzer.Close()
	}

	log.Println("jacorange stopped")
	return exitCode
}
