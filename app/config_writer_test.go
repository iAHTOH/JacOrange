package app

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// Special characters in secrets must survive a save/load round-trip without
// being eaten by YAML quoting or comments.
func TestMarshalYAMLRoundTripsSpecialCharacters(t *testing.T) {
	tricky := []string{
		`pa'ss"wo\rd #1`,
		"line1\nline2\tend",
		`C:\path\to\file`,
		`"quoted"`,
		`'single'`,
		`hash # not a comment`,
		"tab\there",
		"all's in one: \"quoted\" \\ back\nnew\tline # tail",
	}
	for i, raw := range tricky {
		cfg := DefaultConfig()
		cfg.Selezen.Login.U = "user" + string(rune('a'+i))
		cfg.Selezen.Login.P = raw
		cfg.Selezen.Cookie = "sid=" + raw
		cfg.Postgres.DSN = "postgres://u:" + raw + "@localhost:5432/db?sslmode=disable"
		cfg.Kinozal.Cookie = raw
		cfg.Update.GitHubToken = raw

		out := MarshalYAML(cfg)
		// The result must be valid YAML for a real parser.
		var generic map[string]any
		if err := yaml.Unmarshal([]byte(out), &generic); err != nil {
			t.Fatalf("case %d (%q): MarshalYAML produced invalid YAML: %v\n%s", i, raw, err, out)
		}

		var parsed Config
		parseYAMLIntoConfig(out, &parsed)
		if parsed.Selezen.Login.P != raw {
			t.Errorf("case %d: Selezen.Login.P = %q, want %q", i, parsed.Selezen.Login.P, raw)
		}
		if parsed.Selezen.Cookie != "sid="+raw {
			t.Errorf("case %d: Selezen.Cookie = %q, want %q", i, parsed.Selezen.Cookie, "sid="+raw)
		}
		if parsed.Postgres.DSN != cfg.Postgres.DSN {
			t.Errorf("case %d: Postgres.DSN = %q, want %q", i, parsed.Postgres.DSN, cfg.Postgres.DSN)
		}
		if parsed.Kinozal.Cookie != raw {
			t.Errorf("case %d: Kinozal.Cookie = %q, want %q", i, parsed.Kinozal.Cookie, raw)
		}
		if parsed.Update.GitHubToken != raw {
			t.Errorf("case %d: Update.GitHubToken = %q, want %q", i, parsed.Update.GitHubToken, raw)
		}
	}
}

func TestMarshalYAMLSpecialListsAndNestedSecretsRoundTrip(t *testing.T) {
	cfg := DefaultConfig()
	cfg.TrustedProxies = []string{"127.0.0.1", "10.0.0.0/8"}
	cfg.LiveSearch.Trackers = []string{"selezen", "kinozal"}
	cfg.P2P.Federation.BootstrapPeers = []string{"/ip4/1.2.3.4/tcp/6881/p2p/abc"}
	cfg.GlobalProxy = []ProxySettings{{
		Pattern:  `\.onion`,
		UseAuth:  true,
		Username: `u#'"\`,
		Password: "p\n\t\"'\\ #",
		List:     []string{"socks5://127.0.0.1:9050"},
	}}

	out := MarshalYAML(cfg)
	var parsed Config
	parseYAMLIntoConfig(out, &parsed)
	if len(parsed.TrustedProxies) != 2 || parsed.TrustedProxies[1] != "10.0.0.0/8" {
		t.Errorf("TrustedProxies = %v", parsed.TrustedProxies)
	}
	if len(parsed.LiveSearch.Trackers) != 2 || parsed.LiveSearch.Trackers[0] != "selezen" {
		t.Errorf("LiveSearch.Trackers = %v", parsed.LiveSearch.Trackers)
	}
	if len(parsed.P2P.Federation.BootstrapPeers) != 1 || parsed.P2P.Federation.BootstrapPeers[0] != cfg.P2P.Federation.BootstrapPeers[0] {
		t.Errorf("BootstrapPeers = %v", parsed.P2P.Federation.BootstrapPeers)
	}
	if len(parsed.GlobalProxy) != 1 || !reflect.DeepEqual(parsed.GlobalProxy[0], cfg.GlobalProxy[0]) {
		t.Errorf("GlobalProxy = %+v, want %+v", parsed.GlobalProxy, cfg.GlobalProxy)
	}
}

func TestMarshalYAMLLoadConfigRoundTripFromDisk(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Selezen.Cookie = "a=1; b=\"two\"; c='three'; d=back\\slash # tail\nnext"
	cfg.Postgres.DSN = "postgres://u:p'a\"s\\s#@127.0.0.1:5432/db?sslmode=disable"
	dir := t.TempDir()
	path := filepath.Join(dir, "init.yaml")
	if err := os.WriteFile(path, []byte(MarshalYAML(cfg)), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if loaded.Selezen.Cookie != cfg.Selezen.Cookie {
		t.Errorf("Cookie = %q, want %q", loaded.Selezen.Cookie, cfg.Selezen.Cookie)
	}
	if loaded.Postgres.DSN != cfg.Postgres.DSN {
		t.Errorf("DSN = %q, want %q", loaded.Postgres.DSN, cfg.Postgres.DSN)
	}
}

func TestMarshalYAMLDoesNotUseOldHandBuiltOnlyFormat(t *testing.T) {
	out := MarshalYAML(DefaultConfig())
	if !strings.HasPrefix(out, "---\n") {
		t.Errorf("init.yaml must start with document marker:\n%s", out[:min(80, len(out))])
	}
	if strings.Contains(out, "evercache") || strings.Contains(out, "timeSync") {
		t.Errorf("obsolete keys returned:\n%s", out)
	}
}
