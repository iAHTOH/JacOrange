package pgdb

import (
	"context"
	"sort"
	"strings"
	"testing"
)

// The table is a contract: the brief names the columns and the indexes, and
// the rest of the project (the stats card, the admin page, psql sessions of the
// operator) reads it by those names. This test fails the moment a column is
// renamed, dropped or silently gains a different type.
func TestTorrentsTableMatchesTheBrief(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()

	want := map[string]string{
		"id":             "text",
		"tracker":        "text",
		"url":            "text",
		"title":          "text",
		"original_title": "text",
		"relased":        "integer",
		"size":           "bigint",
		"create_time":    "timestamp with time zone",
		"update_time":    "timestamp with time zone",
		"sid":            "integer",
		"pir":            "integer",
		"magnet":         "text",
		"videotype":      "text",
		"quality":        "integer",
		"voices":         "ARRAY",
		"seasons":        "ARRAY",
		"kp_id":          "text",
		"imdb_id":        "text",
		"types":          "ARRAY",
		"raw_meta":       "jsonb",
		// Bookkeeping the engine needs on top of the brief.
		"bucket_key": "text",
		"btih":       "bytea",
		"seq_id":     "bigint",
	}
	rows, err := db.pool.Query(ctx, `
		SELECT column_name, data_type
		  FROM information_schema.columns
		 WHERE table_name = 'torrents'`)
	if err != nil {
		t.Fatalf("columns: %v", err)
	}
	defer rows.Close()
	got := map[string]string{}
	for rows.Next() {
		var name, typ string
		if err := rows.Scan(&name, &typ); err != nil {
			t.Fatalf("scan: %v", err)
		}
		got[name] = typ
	}
	for name, typ := range want {
		have, ok := got[name]
		if !ok {
			t.Errorf("column %q is missing from torrents", name)
			continue
		}
		if have != typ {
			t.Errorf("column %q is %q, want %q", name, have, typ)
		}
	}
	for name := range got {
		if _, ok := want[name]; !ok {
			t.Errorf("unexpected column %q in torrents", name)
		}
	}

	// url must be unique: it is the identity the ON CONFLICT clause dedups on.
	var unique bool
	if err := db.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			  FROM pg_index i
			  JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = i.indkey[0]
			 WHERE i.indrelid = 'torrents'::regclass AND i.indisunique AND a.attname = 'url')`).
		Scan(&unique); err != nil {
		t.Fatalf("unique index: %v", err)
	}
	if !unique {
		t.Error("torrents.url has no unique index")
	}

	// Indexes the brief names.
	idxRows, err := db.pool.Query(ctx, `SELECT indexname, indexdef FROM pg_indexes WHERE tablename = 'torrents'`)
	if err != nil {
		t.Fatalf("indexes: %v", err)
	}
	defer idxRows.Close()
	defs := map[string]string{}
	for idxRows.Next() {
		var name, def string
		if err := idxRows.Scan(&name, &def); err != nil {
			t.Fatalf("scan index: %v", err)
		}
		defs[strings.ToLower(def)] = name
	}
	hasIndex := func(fragments ...string) bool {
		for def := range defs {
			ok := true
			for _, f := range fragments {
				if !strings.Contains(def, f) {
					ok = false
					break
				}
			}
			if ok {
				return true
			}
		}
		return false
	}
	for _, check := range []struct {
		what string
		frag []string
	}{
		{"GIN trgm on title", []string{"using gin", "(title gin_trgm_ops)"}},
		{"GIN trgm on original_title", []string{"using gin", "(original_title gin_trgm_ops)"}},
		{"btree on kp_id", []string{"using btree", "(kp_id)"}},
		{"btree on imdb_id", []string{"using btree", "(imdb_id)"}},
		{"btree on tracker", []string{"using btree", "(tracker)"}},
		{"btree on update_time", []string{"using btree", "(update_time)"}},
	} {
		if !hasIndex(check.frag...) {
			names := make([]string, 0, len(defs))
			for _, n := range defs {
				names = append(names, n)
			}
			sort.Strings(names)
			t.Errorf("%s: no such index (have %v)", check.what, names)
		}
	}
}
