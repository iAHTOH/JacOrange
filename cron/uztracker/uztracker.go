package uztracker

import (
	"jacorange/app"
	"jacorange/cron/torrentpier"
	"jacorange/storage"
)

const trackerName = "uztracker"

type Parser struct {
	*torrentpier.Parser
}

func New(cfg app.Config, db storage.Store, dataDir string) *Parser {
	return &Parser{torrentpier.New(torrentpier.Options{
		Name:         trackerName,
		Title:        "UzTracker",
		Settings:     func(c *app.Config) *app.TrackerSettings { return &c.UzTracker },
		AuthRequired: true,
		LoginPath:    "/login",
		LoginCSRF:    true,
		SearchPath:   "tracker",
		Types:        typesForCategory,
	}, cfg, db, dataDir)}
}
