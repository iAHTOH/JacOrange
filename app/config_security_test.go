package app

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestLoadConfigCreatesPrivateFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "init.yaml")
	if _, err := LoadConfig(path); err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat init.yaml: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("init.yaml создан с правами %04o, ожидались 0600", perm)
	}
}

func TestLoadConfigWarnsOnLoosePermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "init.yaml")
	if err := os.WriteFile(path, []byte(MarshalYAML(DefaultConfig())), 0o644); err != nil {
		t.Fatal(err)
	}
	// На некоторых ФС umask может снять биты — выставляем явно.
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(old)

	if _, err := LoadConfig(path); err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if out := buf.String(); !strings.Contains(out, "0600") || !strings.Contains(out, "init.yaml") {
		t.Errorf("ожидалось предупреждение о правах init.yaml, лог: %q", out)
	}

	// Строгие права не должны давать предупреждение.
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	buf.Reset()
	if _, err := LoadConfig(path); err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if out := buf.String(); strings.Contains(out, "0600") {
		t.Errorf("для 0600 не ожидалось предупреждение: %q", out)
	}
}

func TestSecurityConfigKeysRoundTrip(t *testing.T) {
	cfg := DefaultConfig()
	if len(cfg.TrustedProxies) != 0 || len(cfg.AllowedOrigins) != 0 || cfg.AllowUnauthenticatedLocal {
		t.Fatalf("небезопасные значения по умолчанию: proxies=%v origins=%v local=%v",
			cfg.TrustedProxies, cfg.AllowedOrigins, cfg.AllowUnauthenticatedLocal)
	}
	cfg.TrustedProxies = []string{"127.0.0.1", "10.0.0.0/8"}
	cfg.AllowedOrigins = []string{"https://lampa.example"}
	cfg.AllowUnauthenticatedLocal = true

	out := MarshalYAML(cfg)
	for _, key := range []string{"trusted_proxies:", "allowed_origins:", "allow_unauthenticated_local: true"} {
		if !strings.Contains(out, key) {
			t.Errorf("MarshalYAML потерял %q:\n%s", key, out)
		}
	}

	var back Config
	parseYAMLIntoConfig(out, &back)
	if !reflect.DeepEqual(back.TrustedProxies, cfg.TrustedProxies) {
		t.Errorf("trusted_proxies = %v, ожидались %v", back.TrustedProxies, cfg.TrustedProxies)
	}
	if !reflect.DeepEqual(back.AllowedOrigins, cfg.AllowedOrigins) {
		t.Errorf("allowed_origins = %v, ожидались %v", back.AllowedOrigins, cfg.AllowedOrigins)
	}
	if !back.AllowUnauthenticatedLocal {
		t.Error("allow_unauthenticated_local потерян при round-trip")
	}
}

func TestExampleConfigDocumentsSecurityKeys(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "init.yaml.example"))
	if err != nil {
		t.Skipf("no init.yaml.example: %v", err)
	}
	text := string(raw)
	for _, key := range []string{"trusted_proxies:", "allowed_origins:", "allow_unauthenticated_local:"} {
		if !strings.Contains(text, key) {
			t.Errorf("init.yaml.example не содержит %q", key)
		}
	}
	var cfg Config
	parseYAMLIntoConfig(text, &cfg)
	if len(cfg.TrustedProxies) != 0 || len(cfg.AllowedOrigins) != 0 || cfg.AllowUnauthenticatedLocal {
		t.Errorf("шаблон должен по умолчанию не доверять прокси/origins: %+v", cfg)
	}
}
