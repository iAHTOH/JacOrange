package app

import (
	"bytes"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// MarshalYAML renders Config in the init.yaml shape read by parseYAMLIntoConfig.
// The node tree fixes the key order; scalar strings use double-quoted YAML so
// passwords, DSNs, cookies and proxy credentials round-trip safely even when
// they contain quotes, backslashes, '#', newlines or tabs.
func MarshalYAML(cfg Config) string {
	root := mapNode()

	// Server
	addKV(root, "listenip", scalarNode(cfg.ListenIP))
	addKV(root, "listenport", scalarNode(cfg.ListenPort))
	addKV(root, "apikey", scalarNode(cfg.APIKey))
	addKV(root, "devkey", scalarNode(cfg.DevKey))
	addKV(root, "allow_unauthenticated_local", scalarNode(cfg.AllowUnauthenticatedLocal))
	addKV(root, "trusted_proxies", listNode(cfg.TrustedProxies))
	addKV(root, "allowed_origins", listNode(cfg.AllowedOrigins))

	// DB / merge
	addKV(root, "mergeduplicates", scalarNode(cfg.MergeDuplicates))
	addKV(root, "mergenumduplicates", scalarNode(cfg.MergeNumDuplicates))

	// Logging
	addKV(root, "scheduler", scalarNode(cfg.Scheduler))
	addKV(root, "schedulerfile", scalarNode(cfg.SchedulerFile))
	addKV(root, "log", scalarNode(cfg.Log))
	addKV(root, "logParsers", scalarNode(cfg.LogParsers))
	addKV(root, "logRequests", scalarNode(cfg.LogRequests))

	// API access
	addKV(root, "openstats", scalarNode(cfg.OpenStats))
	addKV(root, "opensync", scalarNode(cfg.OpenSync))
	addKV(root, "opensync_v1", scalarNode(cfg.OpenSyncV1))
	addKV(root, "web", scalarNode(cfg.Web))

	// Stats timing
	addKV(root, "timeStatsUpdate", scalarNode(cfg.TimeStatsUpdate))

	// Sync
	addKV(root, "syncapi", scalarNode(cfg.SyncAPI))
	addKV(root, "syncsport", scalarNode(cfg.SyncSport))
	addKV(root, "syncspidr", scalarNode(cfg.SyncSpidr))
	addKV(root, "synctrackers", listNode(cfg.SyncTrackers))
	addKV(root, "disable_trackers", listNode(cfg.DisableTrackers))

	// Runtime
	addKV(root, "maxreadfile", scalarNode(cfg.MaxReadFile))
	addKV(root, "memlimit", scalarNode(cfg.MemLimitMB))
	addKV(root, "gcpercent", scalarNode(cfg.GCPercent))

	// Tracks
	addKV(root, "tracks", scalarNode(cfg.Tracks))
	addKV(root, "tracksmod", scalarNode(cfg.TracksMod))
	addKV(root, "tracksdelay", scalarNode(cfg.TracksDelay))
	addKV(root, "trackslog", scalarNode(cfg.TracksLog))
	addKV(root, "tracksatempt", scalarNode(cfg.TracksAttempt))
	addKV(root, "trackscategory", scalarNode(cfg.TracksCategory))
	ti := mapNode()
	addKV(ti, "task0", scalarNode(cfg.TracksInterval.Task0))
	addKV(ti, "task1", scalarNode(cfg.TracksInterval.Task1))
	addKV(root, "tracksinterval", ti)
	addKV(root, "tsuri", listNode(cfg.TSURI))

	// PostgreSQL storage backend
	pg := mapNode()
	addKV(pg, "dsn", scalarNode(cfg.Postgres.DSN))
	addKV(pg, "max_conns", scalarNode(cfg.Postgres.MaxConns))
	addKV(root, "postgres", pg)

	// Hybrid P2P node: DHT participant, metadata spider, BEP 44 federation
	p2p := mapNode()
	addKV(p2p, "enable", scalarNode(cfg.P2P.Enable))
	addKV(p2p, "listen_port", scalarNode(cfg.P2P.ListenPort))
	addKV(p2p, "external_addr", scalarNode(cfg.P2P.ExternalAddr))
	addKV(p2p, "max_peers_cache", scalarNode(cfg.P2P.MaxPeersCache))
	addKV(p2p, "state_dir", scalarNode(cfg.P2P.StateDir))
	addKV(p2p, "routing_file", scalarNode(cfg.P2P.RoutingFile))
	spider := mapNode()
	addKV(spider, "enable", scalarNode(cfg.P2P.Spider.Enable))
	addKV(spider, "workers", scalarNode(cfg.P2P.Spider.Workers))
	addKV(spider, "queue_size", scalarNode(cfg.P2P.Spider.QueueSize))
	addKV(spider, "max_concurrent", scalarNode(cfg.P2P.Spider.MaxConcurrent))
	addKV(spider, "metadata_timeout", scalarNode(cfg.P2P.Spider.MetadataTimeout))
	addKV(p2p, "spider", spider)
	fed := mapNode()
	addKV(fed, "enable", scalarNode(cfg.P2P.Federation.Enable))
	addKV(fed, "bootstrap_peers", listNode(cfg.P2P.Federation.BootstrapPeers))
	addKV(fed, "publish_interval", scalarNode(cfg.P2P.Federation.PublishInterval))
	addKV(fed, "subscribe_interval", scalarNode(cfg.P2P.Federation.SubscribeInterval))
	addKV(fed, "items_per_bundle", scalarNode(cfg.P2P.Federation.ItemsPerBundle))
	addKV(fed, "bundle_ttl", scalarNode(cfg.P2P.Federation.BundleTTL))
	addKV(p2p, "federation", fed)
	addKV(root, "p2p", p2p)

	// Torznab XML endpoints
	torznab := mapNode()
	addKV(torznab, "enable", scalarNode(cfg.Torznab.Enable))
	addKV(torznab, "enrichTitles", scalarNode(cfg.Torznab.EnrichTitles))
	addKV(root, "torznab", torznab)

	// On-demand tracker search for queries the index does not hold.
	live := mapNode()
	addKV(live, "enable", scalarNode(cfg.LiveSearch.Enable))
	addKV(live, "timeout_ms", scalarNode(cfg.LiveSearch.TimeoutMs))
	addKV(live, "cache_seconds", scalarNode(cfg.LiveSearch.CacheSeconds))
	if len(cfg.LiveSearch.Trackers) > 0 {
		addKV(live, "trackers", flowListNode(cfg.LiveSearch.Trackers))
	}
	addKV(root, "livesearch", live)

	// External Byparr / FlareSolverr service
	flare := mapNode()
	addKV(flare, "enable", scalarNode(cfg.FlareSolverr.Enable))
	addKV(flare, "url", scalarNode(cfg.FlareSolverr.URL))
	addKV(flare, "max_timeout", scalarNode(cfg.FlareSolverr.MaxTimeout))
	if cfg.FlareSolverr.MaxConcurrentSolves > 0 {
		addKV(flare, "max_concurrent_solves", scalarNode(cfg.FlareSolverr.MaxConcurrentSolves))
	}
	addKV(root, "flaresolverr", flare)

	// Self-update (OTA) from GitHub releases.
	upd := mapNode()
	addKV(upd, "enable", scalarNode(cfg.Update.Enable))
	addKV(upd, "check_interval", scalarNode(cfg.Update.CheckInterval))
	addKV(upd, "prerelease", scalarNode(cfg.Update.Prerelease))
	addKV(upd, "github_token", scalarNode(cfg.Update.GitHubToken))
	addKV(upd, "docker", scalarNode(cfg.Update.Docker))
	addKV(upd, "auto", scalarNode(cfg.Update.Auto))
	addKV(root, "update", upd)

	// Учётная запись панели (администратор)
	auth := mapNode()
	addKV(auth, "enable", scalarNode(cfg.Auth.Enable))
	addKV(auth, "login", scalarNode(cfg.Auth.Login))
	addKV(auth, "password_hash", scalarNode(cfg.Auth.PasswordHash))
	addKV(root, "auth", auth)

	// Trackers (same order as types.go)
	addTrackerNode(root, "Rutor", cfg.Rutor)
	addTrackerNode(root, "Megapeer", cfg.Megapeer)
	addTrackerNode(root, "TorrentBy", cfg.TorrentBy)
	addTrackerNode(root, "Kinozal", cfg.Kinozal)
	addTrackerNode(root, "NNMClub", cfg.NNMClub)
	addTrackerNode(root, "Bitru", cfg.Bitru)
	addTrackerNode(root, "Toloka", cfg.Toloka)
	addTrackerNode(root, "Mazepa", cfg.Mazepa)
	addTrackerNode(root, "Rutracker", cfg.Rutracker)
	addTrackerNode(root, "Selezen", cfg.Selezen)
	addTrackerNode(root, "Lostfilm", cfg.Lostfilm)
	addTrackerNode(root, "Animelayer", cfg.Animelayer)
	addTrackerNode(root, "Anidub", cfg.Anidub)
	addTrackerNode(root, "Aniliberty", cfg.Aniliberty)
	addTrackerNode(root, "Knaben", cfg.Knaben)
	addTrackerNode(root, "Anistar", cfg.Anistar)
	addTrackerNode(root, "Anifilm", cfg.Anifilm)
	addTrackerNode(root, "Leproduction", cfg.Leproduction)
	addTrackerNode(root, "Korsars", cfg.Korsars)
	addTrackerNode(root, "Ultradox", cfg.Ultradox)
	addTrackerNode(root, "Viruseproject", cfg.Viruseproject)
	addTrackerNode(root, "Anibelka", cfg.Anibelka)
	addTrackerNode(root, "SubsPlease", cfg.SubsPlease)
	addTrackerNode(root, "Rudub", cfg.Rudub)

	// Proxies
	proxies := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	for _, p := range cfg.GlobalProxy {
		pm := mapNode()
		addKV(pm, "pattern", scalarNode(p.Pattern))
		addKV(pm, "useAuth", scalarNode(p.UseAuth))
		addKV(pm, "BypassOnLocal", scalarNode(p.BypassOnLocal))
		addKV(pm, "username", scalarNode(p.Username))
		addKV(pm, "password", scalarNode(p.Password))
		addKV(pm, "list", listNode(p.List))
		proxies.Content = append(proxies.Content, pm)
	}
	addKV(root, "globalproxy", proxies)

	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(root); err != nil {
		return ""
	}
	_ = enc.Close()
	return "---\n" + buf.String()
}

func addTrackerNode(root *yaml.Node, name string, t TrackerSettings) {
	m := mapNode()
	addKV(m, "host", scalarNode(t.Host))
	if t.Alias != "" {
		addKV(m, "alias", scalarNode(t.Alias))
	}
	if t.Cookie != "" {
		addKV(m, "cookie", scalarNode(t.Cookie))
	}
	if t.FetchMode != "" {
		addKV(m, "fetchmode", scalarNode(t.FetchMode))
	}
	if t.UserAgent != "" {
		addKV(m, "useragent", scalarNode(t.UserAgent))
	}
	if t.InsecureSkipVerify {
		addKV(m, "insecureSkipVerify", scalarNode(true))
	}
	addKV(m, "useproxy", scalarNode(t.UseProxy))
	// reqMinute is still parsed from old files but deliberately not written
	// back: nothing reads it and parseDelay is the actual pacing knob.
	addKV(m, "parseDelay", scalarNode(t.ParseDelay))
	addKV(m, "log", scalarNode(t.Log))
	login := mapNode()
	addKV(login, "u", scalarNode(t.Login.U))
	addKV(login, "p", scalarNode(t.Login.P))
	addKV(m, "login", login)
	addKV(root, name, m)
}

func mapNode() *yaml.Node {
	return &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
}

func keyNode(k string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: k}
}

func addKV(parent *yaml.Node, key string, val *yaml.Node) {
	parent.Content = append(parent.Content, keyNode(key), val)
}

func scalarNode(v any) *yaml.Node {
	switch x := v.(type) {
	case string:
		return stringNode(x)
	case bool:
		val := "false"
		if x {
			val = "true"
		}
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: val}
	case int:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.Itoa(x)}
	case int64:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.FormatInt(x, 10)}
	default:
		return stringNode("")
	}
}

func stringNode(s string) *yaml.Node {
	n := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s}
	if !plainStringSafe(s) {
		n.Style = yaml.DoubleQuotedStyle
	}
	return n
}

// plainStringSafe mirrors the old writer's "plain unless it could be misread"
// rule, so hand-edited files stay readable and tests for plain keys keep
// matching, while every risky value gets a double-quoted YAML scalar.
func plainStringSafe(s string) bool {
	if s == "" || strings.TrimSpace(s) != s {
		return false
	}
	if strings.ContainsAny(s, ":\n\r\t\"'#{}[],&*!|>%@`") {
		return false
	}
	switch strings.ToLower(s) {
	case "true", "false", "null", "yes", "no", "on", "off", "~":
		return false
	}
	if looksNumeric(s) {
		return false
	}
	return true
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

func listNode(items []string) *yaml.Node {
	n := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	for _, item := range items {
		n.Content = append(n.Content, scalarNode(item))
	}
	return n
}

func flowListNode(items []string) *yaml.Node {
	n := listNode(items)
	n.Style = yaml.FlowStyle
	return n
}
