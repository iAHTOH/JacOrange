package server

import (
	"net/http"

	"jacorange/app"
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
	"jacorange/cron/rutrackerru"
	"jacorange/cron/selezen"
	"jacorange/cron/subsplease"
	"jacorange/cron/toloka"
	"jacorange/cron/torrentby"
	"jacorange/cron/ultradox"
	"jacorange/cron/uztracker"
	"jacorange/cron/viruseproject"
	"jacorange/storage"
)

type parserRoute struct {
	Path    string
	Handler func(*Server) http.HandlerFunc
}

type parserRuntimeDef struct {
	Def    app.ParserDef
	New    func(app.Config, storage.Store, string) any
	Bind   func(*Server, any)
	Routes []parserRoute
}

func parserDef(name string) app.ParserDef {
	def, ok := app.ParserDefByName(name)
	if !ok {
		panic("parser registry: missing app.ParserDef for " + name)
	}
	return def
}

func route(path string, handler func(*Server) http.HandlerFunc) parserRoute {
	return parserRoute{Path: path, Handler: handler}
}

func crudRoutes(name string, parse, updateTasks, parseAll, parseLatest func(*Server) http.HandlerFunc) []parserRoute {
	return []parserRoute{
		route("/cron/"+name+"/parse", parse),
		route("/cron/"+name+"/updatetasksparse", updateTasks),
		route("/cron/"+name+"/parsealltask", parseAll),
		route("/cron/"+name+"/parselatest", parseLatest),
	}
}

var parserRuntimeDefs = []parserRuntimeDef{
	{
		Def:  parserDef("anibelka"),
		New:  func(cfg app.Config, db storage.Store, dataDir string) any { return anibelka.New(cfg, db, dataDir) },
		Bind: func(s *Server, p any) { s.AnibelkaParser = p.(*anibelka.Parser) },
		Routes: crudRoutes("anibelka",
			func(s *Server) http.HandlerFunc { return s.handleCronAnibelkaParse },
			func(s *Server) http.HandlerFunc { return s.handleCronAnibelkaUpdateTasksParse },
			func(s *Server) http.HandlerFunc { return s.handleCronAnibelkaParseAllTask },
			func(s *Server) http.HandlerFunc { return s.handleCronAnibelkaParseLatest }),
	},
	{
		Def:    parserDef("anidub"),
		New:    func(cfg app.Config, db storage.Store, dataDir string) any { return anidub.New(cfg, db) },
		Bind:   func(s *Server, p any) { s.AnidubParser = p.(*anidub.Parser) },
		Routes: []parserRoute{route("/cron/anidub/parse", func(s *Server) http.HandlerFunc { return s.handleCronAnidubParse })},
	},
	{
		Def:    parserDef("anifilm"),
		New:    func(cfg app.Config, db storage.Store, dataDir string) any { return anifilm.New(cfg, db, dataDir) },
		Bind:   func(s *Server, p any) { s.AnifilmParser = p.(*anifilm.Parser) },
		Routes: []parserRoute{route("/cron/anifilm/parse", func(s *Server) http.HandlerFunc { return s.handleCronAnifilmParse })},
	},
	{
		Def:    parserDef("aniliberty"),
		New:    func(cfg app.Config, db storage.Store, dataDir string) any { return aniliberty.New(cfg, db) },
		Bind:   func(s *Server, p any) { s.AnilibertyParser = p.(*aniliberty.Parser) },
		Routes: []parserRoute{route("/cron/aniliberty/parse", func(s *Server) http.HandlerFunc { return s.handleCronAnilibertyParse })},
	},
	{
		Def:    parserDef("animelayer"),
		New:    func(cfg app.Config, db storage.Store, dataDir string) any { return animelayer.New(cfg, db) },
		Bind:   func(s *Server, p any) { s.AnimelayerParser = p.(*animelayer.Parser) },
		Routes: []parserRoute{route("/cron/animelayer/parse", func(s *Server) http.HandlerFunc { return s.handleCronAnimelayerParse })},
	},
	{
		Def:    parserDef("anistar"),
		New:    func(cfg app.Config, db storage.Store, dataDir string) any { return anistar.New(cfg, db, dataDir) },
		Bind:   func(s *Server, p any) { s.AnistarParser = p.(*anistar.Parser) },
		Routes: []parserRoute{route("/cron/anistar/parse", func(s *Server) http.HandlerFunc { return s.handleCronAnistarParse })},
	},
	{
		Def:  parserDef("bitru"),
		New:  func(cfg app.Config, db storage.Store, dataDir string) any { return bitru.New(cfg, db, dataDir) },
		Bind: func(s *Server, p any) { s.BitruParser = p.(*bitru.Parser) },
		Routes: crudRoutes("bitru",
			func(s *Server) http.HandlerFunc { return s.handleCronBitruParse },
			func(s *Server) http.HandlerFunc { return s.handleCronBitruUpdateTasksParse },
			func(s *Server) http.HandlerFunc { return s.handleCronBitruParseAllTask },
			func(s *Server) http.HandlerFunc { return s.handleCronBitruParseLatest }),
	},
	{
		Def:  parserDef("bitruapi"),
		New:  func(cfg app.Config, db storage.Store, dataDir string) any { return bitruapi.New(cfg, db, dataDir) },
		Bind: func(s *Server, p any) { s.BitruAPIParser = p.(*bitruapi.Parser) },
		Routes: []parserRoute{
			route("/cron/bitruapi/parse", func(s *Server) http.HandlerFunc { return s.handleCronBitruAPIParse }),
			route("/cron/bitruapi/parsefromdate", func(s *Server) http.HandlerFunc { return s.handleCronBitruAPIParseFromDate }),
		},
	},
	{
		Def:  parserDef("kinozal"),
		New:  func(cfg app.Config, db storage.Store, dataDir string) any { return kinozal.New(cfg, db, dataDir) },
		Bind: func(s *Server, p any) { s.KinozalParser = p.(*kinozal.Parser) },
		Routes: crudRoutes("kinozal",
			func(s *Server) http.HandlerFunc { return s.handleCronKinozalParse },
			func(s *Server) http.HandlerFunc { return s.handleCronKinozalUpdateTasksParse },
			func(s *Server) http.HandlerFunc { return s.handleCronKinozalParseAllTask },
			func(s *Server) http.HandlerFunc { return s.handleCronKinozalParseLatest }),
	},
	{
		Def:    parserDef("knaben"),
		New:    func(cfg app.Config, db storage.Store, dataDir string) any { return knaben.New(cfg, db) },
		Bind:   func(s *Server, p any) { s.KnabenParser = p.(*knaben.Parser) },
		Routes: []parserRoute{route("/cron/knaben/parse", func(s *Server) http.HandlerFunc { return s.handleCronKnabenParse })},
	},
	{
		Def:  parserDef("korsars"),
		New:  func(cfg app.Config, db storage.Store, dataDir string) any { return korsars.New(cfg, db, dataDir) },
		Bind: func(s *Server, p any) { s.KorsarsParser = p.(*korsars.Parser) },
		Routes: crudRoutes("korsars",
			func(s *Server) http.HandlerFunc { return s.handleCronKorsarsParse },
			func(s *Server) http.HandlerFunc { return s.handleCronKorsarsUpdateTasksParse },
			func(s *Server) http.HandlerFunc { return s.handleCronKorsarsParseAllTask },
			func(s *Server) http.HandlerFunc { return s.handleCronKorsarsParseLatest }),
	},
	{
		Def:    parserDef("leproduction"),
		New:    func(cfg app.Config, db storage.Store, dataDir string) any { return leproduction.New(cfg, db, dataDir) },
		Bind:   func(s *Server, p any) { s.LeproductionParser = p.(*leproduction.Parser) },
		Routes: []parserRoute{route("/cron/leproduction/parse", func(s *Server) http.HandlerFunc { return s.handleCronLeproductionParse })},
	},
	{
		Def:  parserDef("lostfilm"),
		New:  func(cfg app.Config, db storage.Store, dataDir string) any { return lostfilm.New(cfg, db) },
		Bind: func(s *Server, p any) { s.LostfilmParser = p.(*lostfilm.Parser) },
		Routes: []parserRoute{
			route("/cron/lostfilm/parse", func(s *Server) http.HandlerFunc { return s.handleCronLostfilmParse }),
			route("/cron/lostfilm/parsepages", func(s *Server) http.HandlerFunc { return s.handleCronLostfilmParsePages }),
			route("/cron/lostfilm/parseseasonpacks", func(s *Server) http.HandlerFunc { return s.handleCronLostfilmParseSeasonPacks }),
			route("/cron/lostfilm/verifypage", func(s *Server) http.HandlerFunc { return s.handleCronLostfilmVerifyPage }),
			route("/cron/lostfilm/stats", func(s *Server) http.HandlerFunc { return s.handleCronLostfilmStats }),
		},
	},
	{
		Def:  parserDef("mazepa"),
		New:  func(cfg app.Config, db storage.Store, dataDir string) any { return mazepa.New(cfg, db, dataDir) },
		Bind: func(s *Server, p any) { s.MazepaParser = p.(*mazepa.Parser) },
		Routes: crudRoutes("mazepa",
			func(s *Server) http.HandlerFunc { return s.handleCronMazepaParse },
			func(s *Server) http.HandlerFunc { return s.handleCronMazepaUpdateTasksParse },
			func(s *Server) http.HandlerFunc { return s.handleCronMazepaParseAllTask },
			func(s *Server) http.HandlerFunc { return s.handleCronMazepaParseLatest }),
	},
	{
		Def:    parserDef("megapeer"),
		New:    func(cfg app.Config, db storage.Store, dataDir string) any { return megapeer.New(cfg, db) },
		Bind:   func(s *Server, p any) { s.MegapeerParser = p.(*megapeer.Parser) },
		Routes: []parserRoute{route("/cron/megapeer/parse", func(s *Server) http.HandlerFunc { return s.handleCronMegapeerParse })},
	},
	{
		Def:  parserDef("nnmclub"),
		New:  func(cfg app.Config, db storage.Store, dataDir string) any { return nnmclub.New(cfg, db, dataDir) },
		Bind: func(s *Server, p any) { s.NNMClubParser = p.(*nnmclub.Parser) },
		Routes: crudRoutes("nnmclub",
			func(s *Server) http.HandlerFunc { return s.handleCronNNMClubParse },
			func(s *Server) http.HandlerFunc { return s.handleCronNNMClubUpdateTasksParse },
			func(s *Server) http.HandlerFunc { return s.handleCronNNMClubParseAllTask },
			func(s *Server) http.HandlerFunc { return s.handleCronNNMClubParseLatest }),
	},
	{
		Def:    parserDef("rudub"),
		New:    func(cfg app.Config, db storage.Store, dataDir string) any { return rudub.New(cfg, db, dataDir) },
		Bind:   func(s *Server, p any) { s.RudubParser = p.(*rudub.Parser) },
		Routes: []parserRoute{route("/cron/rudub/parse", func(s *Server) http.HandlerFunc { return s.handleCronRudubParse })},
	},
	{
		Def:  parserDef("rutor"),
		New:  func(cfg app.Config, db storage.Store, dataDir string) any { return rutor.New(cfg, db, dataDir) },
		Bind: func(s *Server, p any) { s.RutorParser = p.(*rutor.Parser) },
		Routes: crudRoutes("rutor",
			func(s *Server) http.HandlerFunc { return s.handleCronRutorParse },
			func(s *Server) http.HandlerFunc { return s.handleCronRutorUpdateTasksParse },
			func(s *Server) http.HandlerFunc { return s.handleCronRutorParseAllTask },
			func(s *Server) http.HandlerFunc { return s.handleCronRutorParseLatest }),
	},
	{
		Def:  parserDef("rutracker"),
		New:  func(cfg app.Config, db storage.Store, dataDir string) any { return rutracker.New(cfg, db, dataDir) },
		Bind: func(s *Server, p any) { s.RutrackerParser = p.(*rutracker.Parser) },
		Routes: crudRoutes("rutracker",
			func(s *Server) http.HandlerFunc { return s.handleCronRutrackerParse },
			func(s *Server) http.HandlerFunc { return s.handleCronRutrackerUpdateTasksParse },
			func(s *Server) http.HandlerFunc { return s.handleCronRutrackerParseAllTask },
			func(s *Server) http.HandlerFunc { return s.handleCronRutrackerParseLatest }),
	},
	{
		Def:    parserDef("rutrackerru"),
		New:    func(cfg app.Config, db storage.Store, dataDir string) any { return rutrackerru.New(cfg, db, dataDir) },
		Bind:   func(s *Server, p any) { s.RuTrackerRUParser = p.(*rutrackerru.Parser) },
		Routes: []parserRoute{route("/cron/rutrackerru/parse", func(s *Server) http.HandlerFunc { return s.handleCronRuTrackerRUParse })},
	},
	{
		Def:  parserDef("selezen"),
		New:  func(cfg app.Config, db storage.Store, dataDir string) any { return selezen.New(cfg, db, dataDir) },
		Bind: func(s *Server, p any) { s.SelezenParser = p.(*selezen.Parser) },
		Routes: crudRoutes("selezen",
			func(s *Server) http.HandlerFunc { return s.handleCronSelezenParse },
			func(s *Server) http.HandlerFunc { return s.handleCronSelezenUpdateTasksParse },
			func(s *Server) http.HandlerFunc { return s.handleCronSelezenParseAllTask },
			func(s *Server) http.HandlerFunc { return s.handleCronSelezenParseLatest }),
	},
	{
		Def:  parserDef("subsplease"),
		New:  func(cfg app.Config, db storage.Store, dataDir string) any { return subsplease.New(cfg, db, dataDir) },
		Bind: func(s *Server, p any) { s.SubsPleaseParser = p.(*subsplease.Parser) },
		Routes: []parserRoute{
			route("/cron/subsplease/parse", func(s *Server) http.HandlerFunc { return s.handleCronSubsPleaseParse }),
			route("/cron/subsplease/parseshows", func(s *Server) http.HandlerFunc { return s.handleCronSubsPleaseParseShows }),
		},
	},
	{
		Def:  parserDef("toloka"),
		New:  func(cfg app.Config, db storage.Store, dataDir string) any { return toloka.New(cfg, db, dataDir) },
		Bind: func(s *Server, p any) { s.TolokaParser = p.(*toloka.Parser) },
		Routes: crudRoutes("toloka",
			func(s *Server) http.HandlerFunc { return s.handleCronTolokaParse },
			func(s *Server) http.HandlerFunc { return s.handleCronTolokaUpdateTasksParse },
			func(s *Server) http.HandlerFunc { return s.handleCronTolokaParseAllTask },
			func(s *Server) http.HandlerFunc { return s.handleCronTolokaParseLatest }),
	},
	{
		Def:  parserDef("torrentby"),
		New:  func(cfg app.Config, db storage.Store, dataDir string) any { return torrentby.New(cfg, db, dataDir) },
		Bind: func(s *Server, p any) { s.TorrentByParser = p.(*torrentby.Parser) },
		Routes: crudRoutes("torrentby",
			func(s *Server) http.HandlerFunc { return s.handleCronTorrentByParse },
			func(s *Server) http.HandlerFunc { return s.handleCronTorrentByUpdateTasksParse },
			func(s *Server) http.HandlerFunc { return s.handleCronTorrentByParseAllTask },
			func(s *Server) http.HandlerFunc { return s.handleCronTorrentByParseLatest }),
	},
	{
		Def:  parserDef("ultradox"),
		New:  func(cfg app.Config, db storage.Store, dataDir string) any { return ultradox.New(cfg, db, dataDir) },
		Bind: func(s *Server, p any) { s.UltradoxParser = p.(*ultradox.Parser) },
		Routes: crudRoutes("ultradox",
			func(s *Server) http.HandlerFunc { return s.handleCronUltradoxParse },
			func(s *Server) http.HandlerFunc { return s.handleCronUltradoxUpdateTasksParse },
			func(s *Server) http.HandlerFunc { return s.handleCronUltradoxParseAllTask },
			func(s *Server) http.HandlerFunc { return s.handleCronUltradoxParseLatest }),
	},
	{
		Def:    parserDef("uztracker"),
		New:    func(cfg app.Config, db storage.Store, dataDir string) any { return uztracker.New(cfg, db, dataDir) },
		Bind:   func(s *Server, p any) { s.UzTrackerParser = p.(*uztracker.Parser) },
		Routes: []parserRoute{route("/cron/uztracker/parse", func(s *Server) http.HandlerFunc { return s.handleCronUzTrackerParse })},
	},
	{
		Def:    parserDef("viruseproject"),
		New:    func(cfg app.Config, db storage.Store, dataDir string) any { return viruseproject.New(cfg, db, dataDir) },
		Bind:   func(s *Server, p any) { s.ViruseprojectParser = p.(*viruseproject.Parser) },
		Routes: []parserRoute{route("/cron/viruseproject/parse", func(s *Server) http.HandlerFunc { return s.handleCronViruseprojectParse })},
	},
}

func (s *Server) registerParserRoutes(mux *http.ServeMux) {
	for _, def := range parserRuntimeDefs {
		for _, r := range def.Routes {
			mux.HandleFunc(r.Path, r.Handler(s))
		}
	}
}
