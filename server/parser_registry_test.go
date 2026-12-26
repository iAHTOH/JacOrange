package server

import (
	"strings"
	"testing"

	"jacorange/app"
)

func TestParserRegistryIsComplete(t *testing.T) {
	defs := app.ParserDefs()
	if len(defs) != 25 {
		t.Fatalf("app.ParserDefs has %d entries, want 25 parsers", len(defs))
	}
	seenNames := map[string]bool{}
	seenSections := map[string]bool{}
	cfg := app.DefaultConfig()
	yamlOut := app.MarshalYAML(cfg)
	for _, def := range defs {
		if def.Name == "" || def.Section == "" || def.Config == nil {
			t.Errorf("incomplete parser def: %+v", def)
			continue
		}
		if seenNames[def.Name] {
			t.Errorf("duplicate parser name %q", def.Name)
		}
		seenNames[def.Name] = true
		if def.SharedConfig {
			continue
		}
		if seenSections[def.Section] {
			t.Errorf("duplicate config section %q", def.Section)
		}
		seenSections[def.Section] = true
		got := def.Config(&cfg)
		if got == nil || *got != def.Default {
			t.Errorf("%s: DefaultConfig did not use registry defaults: got %+v want %+v", def.Name, got, def.Default)
		}
		if !strings.Contains(yamlOut, "\n"+def.Section+":\n") {
			t.Errorf("%s: MarshaYAML is missing section %s", def.Name, def.Section)
		}
		if _, ok := app.TrackerSettingsByName(&cfg, def.Section); !ok {
			t.Errorf("%s: config loader cannot resolve section %s", def.Name, def.Section)
		}
		if _, ok := app.ParserDefByName(def.Name); !ok {
			t.Errorf("ParserDefByName(%q) failed", def.Name)
		}
	}

	runtimeByName := map[string]parserRuntimeDef{}
	routes := map[string]string{}
	for _, rd := range parserRuntimeDefs {
		if _, dup := runtimeByName[rd.Def.Name]; dup {
			t.Errorf("duplicate runtime parser %q", rd.Def.Name)
		}
		runtimeByName[rd.Def.Name] = rd
		if rd.New == nil || rd.Bind == nil {
			t.Errorf("%s: runtime parser lacks constructor/binder", rd.Def.Name)
		}
		if len(rd.Routes) == 0 {
			t.Errorf("%s: runtime parser has no cron routes", rd.Def.Name)
		}
		for _, r := range rd.Routes {
			if !strings.HasPrefix(r.Path, "/cron/"+rd.Def.Name+"/") {
				t.Errorf("%s: route %q does not belong to parser", rd.Def.Name, r.Path)
			}
			if r.Handler == nil {
				t.Errorf("%s: route %q has no handler", rd.Def.Name, r.Path)
			}
			if prev, ok := routes[r.Path]; ok {
				t.Errorf("route %s registered twice (%s and %s)", r.Path, prev, rd.Def.Name)
			}
			routes[r.Path] = rd.Def.Name
		}
	}
	for _, def := range defs {
		if _, ok := runtimeByName[def.Name]; !ok {
			t.Errorf("parser %s is declared in config but has no runtime registration", def.Name)
		}
	}
	for name := range runtimeByName {
		if _, ok := app.ParserDefByName(name); !ok {
			t.Errorf("runtime parser %s is missing from app.ParserDefs", name)
		}
	}
	if len(trackerNames) != len(app.ParserDefs()) {
		t.Errorf("trackerNames has %d entries, want %d", len(trackerNames), len(app.ParserDefs()))
	}
	for _, def := range app.ParserDefs() {
		if trackerSections[def.Name] != def.Section {
			t.Errorf("trackerSections[%s] = %q, want %q", def.Name, trackerSections[def.Name], def.Section)
		}
	}
}
