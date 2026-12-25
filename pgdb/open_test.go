package pgdb

import (
	"strings"
	"testing"

	"jacorange/app"
)

func TestOpenRequiresDSN(t *testing.T) {
	cfg := app.DefaultConfig()
	cfg.Postgres.DSN = ""
	_, err := Open(cfg, t.TempDir())
	if err == nil {
		t.Fatal("Open with an empty DSN succeeded")
	}
	if !strings.Contains(err.Error(), "postgres.dsn") {
		t.Errorf("error = %q, want it to name postgres.dsn", err)
	}
}

func TestOpenReportsUnreachablePostgreSQL(t *testing.T) {
	cfg := app.DefaultConfig()
	cfg.Postgres.DSN = "postgres://user:pass@127.0.0.1:1/jacorange?sslmode=disable&connect_timeout=1"
	cfg.Postgres.MaxConns = 1
	_, err := Open(cfg, t.TempDir())
	if err == nil {
		t.Fatal("Open against a closed port succeeded")
	}
	if !strings.Contains(err.Error(), "PostgreSQL") {
		t.Errorf("error = %q, want a clear PostgreSQL diagnostic", err)
	}
}
