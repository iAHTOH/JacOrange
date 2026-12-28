package app

// ParserDef is the single declarative description of a tracker parser's
// configuration: its cron/route name, its init.yaml section, aliases and
// defaults. The config loader, YAML writer, /trackers registry and the
// server's parser runtime all derive from this list instead of maintaining
// separate rosters.
type ParserDef struct {
	Name         string
	Section      string
	Aliases      []string
	SharedConfig bool
	Default      TrackerSettings
	Config       func(*Config) *TrackerSettings
}

func trackerDefaults(host string, reqMinute, parseDelay int, insecure bool) TrackerSettings {
	return TrackerSettings{
		Host:               host,
		ReqMinute:          reqMinute,
		ParseDelay:         parseDelay,
		InsecureSkipVerify: insecure,
	}
}

var parserDefs = []ParserDef{
	{Name: "anibelka", Section: "Anibelka", Default: trackerDefaults("https://anibelka.com", 8, 7000, false), Config: func(c *Config) *TrackerSettings { return &c.Anibelka }},
	{Name: "anidub", Section: "Anidub", Default: trackerDefaults("https://tr.anidub.com", 8, 7000, false), Config: func(c *Config) *TrackerSettings { return &c.Anidub }},
	{Name: "anifilm", Section: "Anifilm", Default: trackerDefaults("https://anifilm.pro", 8, 7000, false), Config: func(c *Config) *TrackerSettings { return &c.Anifilm }},
	{Name: "aniliberty", Section: "Aniliberty", Aliases: []string{"Anilibria"}, Default: trackerDefaults("https://aniliberty.top", 8, 7000, false), Config: func(c *Config) *TrackerSettings { return &c.Aniliberty }},
	{Name: "animelayer", Section: "Animelayer", Default: trackerDefaults("https://animelayer.ru", 8, 7000, false), Config: func(c *Config) *TrackerSettings { return &c.Animelayer }},
	{Name: "anistar", Section: "Anistar", Default: trackerDefaults("https://anistar.org", 8, 7000, false), Config: func(c *Config) *TrackerSettings { return &c.Anistar }},
	{Name: "bitru", Section: "Bitru", Default: trackerDefaults("https://bitru.org", 8, 7000, false), Config: func(c *Config) *TrackerSettings { return &c.Bitru }},
	{Name: "bitruapi", Section: "Bitru", SharedConfig: true, Default: trackerDefaults("https://bitru.org", 8, 7000, false), Config: func(c *Config) *TrackerSettings { return &c.Bitru }},
	{Name: "kinozal", Section: "Kinozal", Default: trackerDefaults("https://kinozal.guru", 8, 7000, false), Config: func(c *Config) *TrackerSettings { return &c.Kinozal }},
	{Name: "knaben", Section: "Knaben", Default: trackerDefaults("https://api.knaben.org", 8, 7000, false), Config: func(c *Config) *TrackerSettings { return &c.Knaben }},
	{Name: "korsars", Section: "Korsars", Default: trackerDefaults("https://korsars.pro", 8, 7000, false), Config: func(c *Config) *TrackerSettings { return &c.Korsars }},
	{Name: "leproduction", Section: "Leproduction", Default: trackerDefaults("https://www.le-production.tv", 8, 7000, false), Config: func(c *Config) *TrackerSettings { return &c.Leproduction }},
	{Name: "lostfilm", Section: "Lostfilm", Default: trackerDefaults("https://www.lostfilm.tv", 8, 7000, false), Config: func(c *Config) *TrackerSettings { return &c.Lostfilm }},
	{Name: "mazepa", Section: "Mazepa", Default: trackerDefaults("https://mazepa.to", 8, 7000, false), Config: func(c *Config) *TrackerSettings { return &c.Mazepa }},
	{Name: "megapeer", Section: "Megapeer", Default: trackerDefaults("https://megapeer.vip", 8, 7000, false), Config: func(c *Config) *TrackerSettings { return &c.Megapeer }},
	{Name: "nnmclub", Section: "NNMClub", Default: trackerDefaults("https://nnmclub.to", 8, 7000, false), Config: func(c *Config) *TrackerSettings { return &c.NNMClub }},
	{Name: "rudub", Section: "Rudub", Default: trackerDefaults("https://rudub.world", 8, 7000, false), Config: func(c *Config) *TrackerSettings { return &c.Rudub }},
	{Name: "rutor", Section: "Rutor", Default: trackerDefaults("https://rutor.is", 8, 7000, false), Config: func(c *Config) *TrackerSettings { return &c.Rutor }},
	{Name: "rutracker", Section: "Rutracker", Default: trackerDefaults("https://rutracker.org", 8, 7000, false), Config: func(c *Config) *TrackerSettings { return &c.Rutracker }},
	{Name: "rutrackerru", Section: "RuTrackerRU", Aliases: []string{"rutracker-ru"}, Default: trackerDefaults("http://rutracker.ru", 8, 7000, false), Config: func(c *Config) *TrackerSettings { return &c.RuTrackerRU }},
	{Name: "selezen", Section: "Selezen", Default: trackerDefaults("https://use.selezen.club", 8, 7000, false), Config: func(c *Config) *TrackerSettings { return &c.Selezen }},
	{Name: "subsplease", Section: "SubsPlease", Default: trackerDefaults("https://subsplease.org", 30, 1000, false), Config: func(c *Config) *TrackerSettings { return &c.SubsPlease }},
	{Name: "toloka", Section: "Toloka", Default: trackerDefaults("https://toloka.to", 8, 7000, false), Config: func(c *Config) *TrackerSettings { return &c.Toloka }},
	{Name: "torrentby", Section: "TorrentBy", Default: trackerDefaults("https://torrent.by", 8, 7000, true), Config: func(c *Config) *TrackerSettings { return &c.TorrentBy }},
	{Name: "ultradox", Section: "Ultradox", Default: trackerDefaults("https://ultradox.vip", 8, 7000, false), Config: func(c *Config) *TrackerSettings { return &c.Ultradox }},
	{Name: "uztracker", Section: "UzTracker", Default: trackerDefaults("https://uztracker.me", 8, 7000, false), Config: func(c *Config) *TrackerSettings { return &c.UzTracker }},
	{Name: "viruseproject", Section: "Viruseproject", Default: trackerDefaults("https://viruseproject.tv", 8, 7000, false), Config: func(c *Config) *TrackerSettings { return &c.Viruseproject }},
}

// ParserDefs returns the parser registry in stable order.
func ParserDefs() []ParserDef {
	return append([]ParserDef(nil), parserDefs...)
}

// ParserDefByName looks a parser up by cron name, section name or alias.
func ParserDefByName(name string) (ParserDef, bool) {
	for _, def := range parserDefs {
		if def.Name == name || def.Section == name {
			return def, true
		}
		for _, alias := range def.Aliases {
			if alias == name {
				return def, true
			}
		}
	}
	return ParserDef{}, false
}
