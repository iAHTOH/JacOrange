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
	"syscall"
	"time"

	"jacred/app"
	"jacred/background"
	"jacred/core"
	"jacred/filedb"
	"jacred/internal/p2p"
	"jacred/pgdb"
	"jacred/server"
	"jacred/tracks"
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
	// Subcommands come before anything else is set up: `maintain` reads the
	// database files directly and must work when the server cannot start,
	// which is the case it exists for.
	if len(os.Args) > 1 && os.Args[1] == "maintain" {
		os.Exit(runMaintain(os.Args[2:]))
	}

	cfg, err := app.LoadConfig("init.yaml")
	if err != nil {
		log.Fatal(err)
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
	// embedded browser any more: jacred only points at the service's /v1 URL.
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

	// Storage backend: PostgreSQL when postgres.enable is set, otherwise the
	// bucket-file store under Data/fdb. Both satisfy filedb.Storage, so every
	// handler, parser and background job is backend-agnostic.
	var db filedb.Storage
	if cfg.Postgres.Enable {
		pdb, err := pgdb.New(cfg, "Data")
		if err != nil {
			log.Fatalf("postgres: %v", err)
		}
		defer pdb.Close()
		db = pdb
		log.Printf("storage: postgresql")
	} else {
		_ = os.MkdirAll(filepath.Join("Data", "fdb"), 0o755)
		fdb := filedb.New(cfg, "Data")
		if err := fdb.RebuildIndexes(); err != nil {
			log.Fatal(err)
		}
		// Persist migrated index immediately so old C# epoch values don't survive restarts.
		if err := fdb.SaveChangesToFileNow(); err != nil {
			log.Printf("warning: failed to persist migrated index: %v", err)
		}
		db = fdb
		log.Printf("storage: bucket files (Data/fdb)")
	}
	// Контекст с отменой для всех фоновых горутин
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go db.RunBackgroundJobs(ctx)
	go background.RunTrackersCron(ctx, db, "Data", cfg.Evercache.Enable && cfg.Evercache.ValidHour <= 0)

	tracksDB := tracks.New("Data")
	if err := tracksDB.Load(); err != nil {
		log.Printf("tracks load error: %v", err)
	} else {
		log.Printf("tracks loaded: %d", tracksDB.Count())
	}
	filedb.SetFFProbeLookup(func(magnet string, types []string) []filedb.FFStreamLite {
		streams, ok := tracksDB.GetByMagnet(magnet, types, true)
		if !ok || len(streams) == 0 {
			return nil
		}
		out := make([]filedb.FFStreamLite, 0, len(streams))
		for _, s := range streams {
			lite := filedb.FFStreamLite{CodecType: s.CodecType}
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
					go manager.RunLoop(ctx, i)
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

	// P2P-узел (DHT + паук ut_metadata + федерация BEP 44). Требует
	// PostgreSQL: btih-ключ — единственное, чем можно адресовать торрент,
	// которого нет ни на одном трекере.
	if cfg.P2P.Enable && cfg.Postgres.Enable {
		pdb, _ := db.(*pgdb.DB)
		if pdb == nil {
			log.Printf("p2p: отключён — хранилище не PostgreSQL")
		} else {
			node, err := p2p.New(p2p.Config{
				Settings: cfg.P2P,
				Store:    pdb,
				Logf:     log.Printf,
			})
			if err != nil {
				log.Printf("p2p: %v — узел не запущен", err)
			} else {
				// Живой адрес узла подставляется в x.pe= магнитов, которые
				// получает Lampa: один работающий узел в сваре — это то, что
				// делает magnet скачиваемым при заблокированных трекерах.
				pdb.SetPeerHint(node.ExternalAddrString)
				srv.SetP2P(node)
				go node.Run(ctx)
				go func() {
					<-ctx.Done()
					_ = node.Close()
				}()
				log.Printf("p2p: узел запущен (порт %d, публичный ключ %s)", cfg.P2P.ListenPortOr(), node.Key().PublicHex()[:16])
			}
		}
	} else if cfg.P2P.Enable {
		log.Printf("p2p: отключён — включите postgres.enable")
	}

	// Config hot-reload: check init.yaml mtime every 10 seconds
	reloader := background.NewConfigReloader("init.yaml", cfg)
	reloader.OnReload(func(newCfg app.Config) {
		srv.UpdateConfig(newCfg)
	})
	go reloader.Run(ctx)

	srv.Background(func() { srv.RunStatsLoop(ctx) })
	go background.RunSyncCron(ctx, cfg, db)
	go background.RunSyncSpidr(ctx, cfg, db)
	go background.RunEvercacheCron(ctx, db)
	addr := listenAddress(cfg.ListenIP, cfg.ListenPort)

	httpServer := &http.Server{
		Addr:         addr,
		Handler:      srv.Handler(),
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 0, // no limit — cron parsers can run 10+ minutes
		IdleTimeout:  60 * time.Second,
	}

	// Запуск HTTP-сервера в горутине
	go func() {
		log.Printf("jacred listening on %s", addr)
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("http server error: %v", err)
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
	srv.SetScheduler(sched)
	go sched.Run(ctx)

	// Ожидание сигнала завершения
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	sig := <-quit
	log.Printf("received signal %v, shutting down...", sig)

	// Отмена контекста для фоновых горутин
	cancel()

	// Graceful shutdown HTTP-сервера (15 секунд на завершение текущих запросов)
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer shutdownCancel()

	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		log.Printf("http server shutdown error: %v", err)
	}

	// Wait for tracked Server-owned goroutines (stats refresh, RunStatsLoop)
	// to finish so we don't kill an in-flight stats.json write.
	srv.Wait()

	// Stop waiting on the external solver (no local browser to close).
	core.CloseFlareService()

	// Persist pending session/CF-auto state (writes are debounced during runtime).
	core.FlushSessionStore()
	core.FlushCFAuto()

	// Drain buffered parser/fdb logs so the last few entries hit disk before exit.
	core.CloseParserLogs()
	db.CloseFdbLog()

	// Shutdown native tracks analyzer (close torrent client)
	if nativeAnalyzer != nil {
		nativeAnalyzer.Close()
	}

	// Flush dirty buckets and save masterDb. Both are no-ops in PostgreSQL
	// mode, where every write is already durable.
	log.Println("saving database...")
	if n := db.FlushDirtyBuckets(); n > 0 {
		log.Printf("flushed %d dirty buckets", n)
	}
	if err := db.SaveChangesToFileNow(); err != nil {
		log.Printf("error saving masterDb: %v", err)
	} else {
		log.Println("database saved successfully")
	}

	log.Println("jacred stopped")
}
