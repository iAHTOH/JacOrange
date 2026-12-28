package rutrackerru

import (
	"jacorange/app"
	"jacorange/cron/torrentpier"
	"jacorange/storage"
)

const trackerName = "rutrackerru"

type Parser struct {
	*torrentpier.Parser
}

func New(cfg app.Config, db storage.Store, dataDir string) *Parser {
	return &Parser{torrentpier.New(torrentpier.Options{
		Name:         trackerName,
		Title:        "RuTracker.RU",
		Settings:     func(c *app.Config) *app.TrackerSettings { return &c.RuTrackerRU },
		AuthRequired: false,
		LoginPath:    "/login.php",
		SearchPath:   "tracker.php",
		Types:        typesForCategory,
	}, cfg, db, dataDir)}
}
