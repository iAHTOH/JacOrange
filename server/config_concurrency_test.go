package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"jacorange/app"
)

// Two independent settings saves must not overwrite each other's changes:
// the read-modify-write path is serialized by one mutex.
func TestConcurrentConfigWritesPreserveEachOthersChanges(t *testing.T) {
	cfg := app.DefaultConfig()
	s, _ := newAuthServer(t, cfg)

	trackerBody, err := json.Marshal(app.TrackerSettings{
		Host:       "https://kinozal.new",
		ParseDelay: 1234,
	})
	if err != nil {
		t.Fatal(err)
	}

	for round := 0; round < 3; round++ {
		var wg sync.WaitGroup
		var codeA, codeB int
		wg.Add(2)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodPost, "/admin/config", strings.NewReader(`{"Selezen":{"parseDelay":4321}}`))
			req.RemoteAddr = "127.0.0.1:1234"
			rec := httptest.NewRecorder()
			s.handleAdminConfigSave(rec, req)
			codeA = rec.Code
		}()
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodPost, "/admin/tracker-settings?name=Kinozal", strings.NewReader(string(trackerBody)))
			req.RemoteAddr = "127.0.0.1:1234"
			rec := httptest.NewRecorder()
			s.handleAdminTrackerSettings(rec, req)
			codeB = rec.Code
		}()
		wg.Wait()
		if codeA != http.StatusOK || codeB != http.StatusOK {
			t.Fatalf("round %d: statuses = %d/%d, want 200/200", round, codeA, codeB)
		}
		reloaded, err := app.LoadConfig("init.yaml")
		if err != nil {
			t.Fatalf("round %d: reload: %v", round, err)
		}
		if reloaded.Selezen.ParseDelay != 4321 {
			t.Fatalf("round %d: Selezen.parseDelay = %d, want 4321", round, reloaded.Selezen.ParseDelay)
		}
		if reloaded.Kinozal.Host != "https://kinozal.new" || reloaded.Kinozal.ParseDelay != 1234 {
			t.Fatalf("round %d: Kinozal = %+v, want saved settings", round, reloaded.Kinozal)
		}
	}
}
