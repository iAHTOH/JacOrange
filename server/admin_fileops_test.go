package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Snapshot restore belonged to the bucket-file backend; after the move to
// storage.Store the endpoint must say so explicitly instead of pretending a
// PostgreSQL deployment has file snapshots.
func TestDevRestoreBucketReportsFileBackendRemoved(t *testing.T) {
	s := newJobTestServer(t)
	cfg := s.GetConfig()
	cfg.AllowUnauthenticatedLocal = true
	s.UpdateConfig(cfg)
	req := httptest.NewRequest(http.MethodPost, "/dev/restorebucket?key=a:b", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	rec := httptest.NewRecorder()
	s.handleDevRestoreBucket(rec, req)
	if rec.Code != http.StatusGone {
		t.Fatalf("status = %d, want 410 Gone: %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("response is not JSON: %v (%s)", err, rec.Body.String())
	}
	if body["ok"] != false || !strings.Contains(strings.ToLower(asString(body["error"])), "file backend") {
		t.Errorf("body = %v, want ok=false and an explicit file-backend-removed error", body)
	}
}

// /jsondb/save stays as a compatible acknowledgement for old clients; it must
// not reach for any file-backend persistence hook.
func TestJSONDBSaveAcknowledgesWithoutFileBackend(t *testing.T) {
	s := newJobTestServer(t)
	rec := httptest.NewRecorder()
	s.handleJSONDBSave(rec, httptest.NewRequest(http.MethodGet, "/jsondb/save", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "ok" {
		t.Fatalf("response = %d %q, want 200 ok", rec.Code, rec.Body.String())
	}
}
