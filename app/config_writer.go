package app

import (
	"fmt"
	"strconv"
	"strings"
)

// MarshalYAML renders Config in the init.yaml shape read by parseYAMLIntoConfig.
// Stable order, no comments. Values go through yamlScalar for safe quoting.
func MarshalYAML(cfg Config) string {
	var b strings.Builder
	b.WriteString("---\n")

	// Server
	writeScalar(&b, "listenip", cfg.ListenIP)
	writeScalar(&b, "listenport", cfg.ListenPort)
	writeScalar(&b, "apikey", cfg.APIKey)
	writeScalar(&b, "devkey", cfg.DevKey)
	writeScalar(&b, "allow_unauthenticated_local", cfg.AllowUnauthenticatedLocal)
	writeList(&b, "trusted_proxies", cfg.TrustedProxies)
	writeList(&b, "allowed_origins", cfg.AllowedOrigins)
	b.WriteString("\n")

	// DB / merge
	writeScalar(&b, "fdbPathLevels", cfg.FDBPathLevels)
	writeScalar(&b, "mergeduplicates", cfg.MergeDuplicates)
	writeScalar(&b, "mergenumduplicates", cfg.MergeNumDuplicates)
	b.WriteString("\n")

	// Logging
	writeScalar(&b, "scheduler", cfg.Scheduler)
	writeScalar(&b, "schedulerfile", cfg.SchedulerFile)
	writeScalar(&b, "log", cfg.Log)
	writeScalar(&b, "logParsers", cfg.LogParsers)
	writeScalar(&b, "logRequests", cfg.LogRequests)
	writeScalar(&b, "logFdb", cfg.LogFdb)
	writeScalar(&b, "logFdbRetentionDays", cfg.LogFdbRetentionDays)
	writeScalar(&b, "logFdbMaxSizeMb", cfg.LogFdbMaxSizeMb)
	writeScalar(&b, "logFdbMaxFiles", cfg.LogFdbMaxFiles)
	b.WriteString("\n")

	// API access
	writeScalar(&b, "openstats", cfg.OpenStats)
	writeScalar(&b, "opensync", cfg.OpenSync)
	writeScalar(&b, "opensync_v1", cfg.OpenSyncV1)
	writeScalar(&b, "web", cfg.Web)
	b.WriteString("\n")

	// Stats/sync timing
	writeScalar(&b, "timeStatsUpdate", cfg.TimeStatsUpdate)
	writeScalar(&b, "timeSync", cfg.TimeSync)
	writeScalar(&b, "timeSyncSpidr", cfg.TimeSyncSpidr)
	b.WriteString("\n")

	// Sync
	writeScalar(&b, "syncapi", cfg.SyncAPI)
	writeScalar(&b, "syncsport", cfg.SyncSport)
	writeScalar(&b, "syncspidr", cfg.SyncSpidr)
	writeList(&b, "synctrackers", cfg.SyncTrackers)
	writeList(&b, "disable_trackers", cfg.DisableTrackers)
	b.WriteString("\n")

	// Runtime
	writeScalar(&b, "maxreadfile", cfg.MaxReadFile)
	writeScalar(&b, "memlimit", cfg.MemLimitMB)
	writeScalar(&b, "gcpercent", cfg.GCPercent)
	b.WriteString("\n")

	// Tracks
	writeScalar(&b, "tracks", cfg.Tracks)
	writeScalar(&b, "tracksmod", cfg.TracksMod)
	writeScalar(&b, "tracksdelay", cfg.TracksDelay)
	writeScalar(&b, "trackslog", cfg.TracksLog)
	writeScalar(&b, "tracksatempt", cfg.TracksAttempt)
	writeScalar(&b, "trackscategory", cfg.TracksCategory)
	b.WriteString("tracksinterval:\n")
	writeIndented(&b, 2, "task0", cfg.TracksInterval.Task0)
	writeIndented(&b, 2, "task1", cfg.TracksInterval.Task1)
	writeList(&b, "tsuri", cfg.TSURI)
	b.WriteString("\n")

	// Evercache
	b.WriteString("evercache:\n")
	writeIndented(&b, 2, "enable", cfg.Evercache.Enable)
	writeIndented(&b, 2, "validHour", cfg.Evercache.ValidHour)
	writeIndented(&b, 2, "maxOpenWriteTask", cfg.Evercache.MaxOpenWriteTask)
	writeIndented(&b, 2, "dropCacheTake", cfg.Evercache.DropCacheTake)
	b.WriteString("\n")

	// PostgreSQL storage backend
	b.WriteString("postgres:\n")
	writeIndented(&b, 2, "enable", cfg.Postgres.Enable)
	writeIndented(&b, 2, "dsn", cfg.Postgres.DSN)
	writeIndented(&b, 2, "max_conns", cfg.Postgres.MaxConns)
	b.WriteString("\n")

	// Hybrid P2P node: DHT participant, metadata spider, BEP 44 federation
	b.WriteString("p2p:\n")
	writeIndented(&b, 2, "enable", cfg.P2P.Enable)
	writeIndented(&b, 2, "listen_port", cfg.P2P.ListenPort)
	writeIndented(&b, 2, "external_addr", cfg.P2P.ExternalAddr)
	writeIndented(&b, 2, "max_peers_cache", cfg.P2P.MaxPeersCache)
	writeIndented(&b, 2, "state_dir", cfg.P2P.StateDir)
	writeIndented(&b, 2, "routing_file", cfg.P2P.RoutingFile)
	b.WriteString("  spider:\n")
	writeIndented(&b, 4, "enable", cfg.P2P.Spider.Enable)
	writeIndented(&b, 4, "workers", cfg.P2P.Spider.Workers)
	writeIndented(&b, 4, "queue_size", cfg.P2P.Spider.QueueSize)
	writeIndented(&b, 4, "max_concurrent", cfg.P2P.Spider.MaxConcurrent)
	writeIndented(&b, 4, "metadata_timeout", cfg.P2P.Spider.MetadataTimeout)
	b.WriteString("  federation:\n")
	writeIndented(&b, 4, "enable", cfg.P2P.Federation.Enable)
	if len(cfg.P2P.Federation.BootstrapPeers) == 0 {
		b.WriteString("    bootstrap_peers: []\n")
	} else {
		quoted := make([]string, 0, len(cfg.P2P.Federation.BootstrapPeers))
		for _, p := range cfg.P2P.Federation.BootstrapPeers {
			quoted = append(quoted, strconv.Quote(p))
		}
		// Written raw: yamlScalar would quote the brackets and the list would
		// read back as one long address.
		b.WriteString("    bootstrap_peers: [" + strings.Join(quoted, ", ") + "]\n")
	}
	writeIndented(&b, 4, "publish_interval", cfg.P2P.Federation.PublishInterval)
	writeIndented(&b, 4, "subscribe_interval", cfg.P2P.Federation.SubscribeInterval)
	writeIndented(&b, 4, "items_per_bundle", cfg.P2P.Federation.ItemsPerBundle)
	writeIndented(&b, 4, "bundle_ttl", cfg.P2P.Federation.BundleTTL)
	b.WriteString("\n")

	// Torznab XML endpoints
	b.WriteString("torznab:\n")
	writeIndented(&b, 2, "enable", cfg.Torznab.Enable)
	writeIndented(&b, 2, "enrichTitles", cfg.Torznab.EnrichTitles)
	b.WriteString("\n")

	// On-demand tracker search for queries the index does not hold.
	b.WriteString("livesearch:\n")
	writeIndented(&b, 2, "enable", cfg.LiveSearch.Enable)
	writeIndented(&b, 2, "timeout_ms", cfg.LiveSearch.TimeoutMs)
	writeIndented(&b, 2, "cache_seconds", cfg.LiveSearch.CacheSeconds)
	if len(cfg.LiveSearch.Trackers) > 0 {
		quoted := make([]string, 0, len(cfg.LiveSearch.Trackers))
		for _, t := range cfg.LiveSearch.Trackers {
			quoted = append(quoted, strconv.Quote(t))
		}
		// Written raw: yamlScalar would quote the brackets and the list would
		// read back as one long tracker name.
		b.WriteString("  trackers: [" + strings.Join(quoted, ", ") + "]\n")
	}
	b.WriteString("\n")

	// External Byparr / FlareSolverr service
	b.WriteString("flaresolverr:\n")
	writeIndented(&b, 2, "enable", cfg.FlareSolverr.Enable)
	writeIndented(&b, 2, "url", cfg.FlareSolverr.URL)
	writeIndented(&b, 2, "max_timeout", cfg.FlareSolverr.MaxTimeout)
	if cfg.FlareSolverr.MaxConcurrentSolves > 0 {
		writeIndented(&b, 2, "max_concurrent_solves", cfg.FlareSolverr.MaxConcurrentSolves)
	}
	b.WriteString("\n")

	// Self-update (OTA) from GitHub releases.
	b.WriteString("update:\n")
	writeIndented(&b, 2, "enable", cfg.Update.Enable)
	writeIndented(&b, 2, "check_interval", cfg.Update.CheckInterval)
	writeIndented(&b, 2, "prerelease", cfg.Update.Prerelease)
	writeIndented(&b, 2, "github_token", cfg.Update.GitHubToken)
	writeIndented(&b, 2, "docker", cfg.Update.Docker)
	writeIndented(&b, 2, "auto", cfg.Update.Auto)
	b.WriteString("\n")

	// Учётная запись панели (администратор)
	b.WriteString("auth:\n")
	writeIndented(&b, 2, "enable", cfg.Auth.Enable)
	writeIndented(&b, 2, "login", cfg.Auth.Login)
	writeIndented(&b, 2, "password_hash", cfg.Auth.PasswordHash)
	b.WriteString("\n")

	// Trackers (same order as types.go)
	writeTracker(&b, "Rutor", cfg.Rutor)
	writeTracker(&b, "Megapeer", cfg.Megapeer)
	writeTracker(&b, "TorrentBy", cfg.TorrentBy)
	writeTracker(&b, "Kinozal", cfg.Kinozal)
	writeTracker(&b, "NNMClub", cfg.NNMClub)
	writeTracker(&b, "Bitru", cfg.Bitru)
	writeTracker(&b, "Toloka", cfg.Toloka)
	writeTracker(&b, "Mazepa", cfg.Mazepa)
	writeTracker(&b, "Rutracker", cfg.Rutracker)
	writeTracker(&b, "Selezen", cfg.Selezen)
	writeTracker(&b, "Lostfilm", cfg.Lostfilm)
	writeTracker(&b, "Animelayer", cfg.Animelayer)
	writeTracker(&b, "Anidub", cfg.Anidub)
	writeTracker(&b, "Aniliberty", cfg.Aniliberty)
	writeTracker(&b, "Knaben", cfg.Knaben)
	writeTracker(&b, "Anistar", cfg.Anistar)
	writeTracker(&b, "Anifilm", cfg.Anifilm)
	writeTracker(&b, "Leproduction", cfg.Leproduction)
	writeTracker(&b, "Korsars", cfg.Korsars)
	writeTracker(&b, "Ultradox", cfg.Ultradox)
	writeTracker(&b, "Viruseproject", cfg.Viruseproject)
	writeTracker(&b, "Anibelka", cfg.Anibelka)
	writeTracker(&b, "SubsPlease", cfg.SubsPlease)
	writeTracker(&b, "Rudub", cfg.Rudub)

	// Proxies
	b.WriteString("globalproxy:\n")
	if len(cfg.GlobalProxy) == 0 {
		b.WriteString("  []\n")
	} else {
		for _, p := range cfg.GlobalProxy {
			b.WriteString(fmt.Sprintf("  - pattern: %s\n", yamlScalar(p.Pattern)))
			b.WriteString(fmt.Sprintf("    useAuth: %s\n", yamlScalar(p.UseAuth)))
			b.WriteString(fmt.Sprintf("    BypassOnLocal: %s\n", yamlScalar(p.BypassOnLocal)))
			b.WriteString(fmt.Sprintf("    username: %s\n", yamlScalar(p.Username)))
			b.WriteString(fmt.Sprintf("    password: %s\n", yamlScalar(p.Password)))
			b.WriteString("    list:\n")
			if len(p.List) == 0 {
				b.WriteString("      []\n")
			} else {
				for _, v := range p.List {
					b.WriteString(fmt.Sprintf("      - %s\n", yamlScalar(v)))
				}
			}
		}
	}

	return b.String()
}

func writeTracker(b *strings.Builder, name string, t TrackerSettings) {
	b.WriteString(name + ":\n")
	writeIndented(b, 2, "host", t.Host)
	if t.Alias != "" {
		writeIndented(b, 2, "alias", t.Alias)
	}
	if t.Cookie != "" {
		writeIndented(b, 2, "cookie", t.Cookie)
	}
	if t.FetchMode != "" {
		writeIndented(b, 2, "fetchmode", t.FetchMode)
	}
	if t.UserAgent != "" {
		writeIndented(b, 2, "useragent", t.UserAgent)
	}
	if t.InsecureSkipVerify {
		writeIndented(b, 2, "insecureSkipVerify", true)
	}
	writeIndented(b, 2, "useproxy", t.UseProxy)
	// reqMinute is deliberately not written. Nothing reads it — parseDelay is
	// what paces a run — and emitting it would put the key back into every
	// file on the next save from /settings, including the ones it was just
	// removed from. It is still *parsed*, so an existing init.yaml loads
	// unchanged; the value simply stops being carried forward, which costs
	// nothing because no code consults it.
	writeIndented(b, 2, "parseDelay", t.ParseDelay)
	writeIndented(b, 2, "log", t.Log)
	b.WriteString("  login:\n")
	writeIndented(b, 4, "u", t.Login.U)
	writeIndented(b, 4, "p", t.Login.P)
	b.WriteString("\n")
}

func writeScalar(b *strings.Builder, key string, v any) {
	b.WriteString(fmt.Sprintf("%s: %s\n", key, yamlScalar(v)))
}

func writeIndented(b *strings.Builder, indent int, key string, v any) {
	b.WriteString(strings.Repeat(" ", indent))
	b.WriteString(fmt.Sprintf("%s: %s\n", key, yamlScalar(v)))
}

func writeList(b *strings.Builder, key string, items []string) {
	if len(items) == 0 {
		b.WriteString(fmt.Sprintf("%s: []\n", key))
		return
	}
	b.WriteString(key + ":\n")
	for _, v := range items {
		b.WriteString(fmt.Sprintf("  - %s\n", yamlScalar(v)))
	}
}

// yamlScalar returns a safely-quoted YAML scalar for the value.
// Strings containing special characters are quoted with double quotes.
func yamlScalar(v any) string {
	switch x := v.(type) {
	case bool:
		if x {
			return "true"
		}
		return "false"
	case int:
		return fmt.Sprintf("%d", x)
	case int64:
		return fmt.Sprintf("%d", x)
	case float64:
		return fmt.Sprintf("%g", x)
	case string:
		return yamlQuoteString(x)
	default:
		return yamlQuoteString(fmt.Sprintf("%v", v))
	}
}

func yamlQuoteString(s string) string {
	if s == "" {
		return `""`
	}
	// Quote if contains special chars, leading/trailing space, or looks like a reserved word
	if strings.ContainsAny(s, ":#\"'\n\t{}[],&*!|>%@`") || strings.HasPrefix(s, " ") || strings.HasSuffix(s, " ") {
		return `"` + strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), `"`, `\"`) + `"`
	}
	lower := strings.ToLower(s)
	switch lower {
	case "true", "false", "null", "yes", "no", "on", "off", "~":
		return `"` + s + `"`
	}
	// Numeric-looking strings should be quoted to avoid type coercion
	if looksNumeric(s) {
		return `"` + s + `"`
	}
	return s
}

func looksNumeric(s string) bool {
	if s == "" {
		return false
	}
	hasDigit := false
	for i, r := range s {
		if r >= '0' && r <= '9' {
			hasDigit = true
			continue
		}
		if (r == '-' || r == '+') && i == 0 {
			continue
		}
		if r == '.' || r == 'e' || r == 'E' {
			continue
		}
		return false
	}
	return hasDigit
}
