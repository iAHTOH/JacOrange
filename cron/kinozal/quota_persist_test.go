package kinozal

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeQuotaFile(t *testing.T, path string, qf quotaFile) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(qf)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// The daily cap window outlives the process: a restart at noon must not send a
// fresh probe at a site that has already spent its day.
func TestQuotaWindowSurvivesARestart(t *testing.T) {
	first := &Parser{DataDir: t.TempDir()}
	first.noteViewLimit()

	second := &Parser{DataDir: first.DataDir}
	second.loadQuota()
	if !second.viewLimitInForce() {
		t.Fatal("the restarted parser sent the window nowhere: the cap would be probed again")
	}
	if err := second.viewLimitErr(); err == nil {
		t.Error("the restored window does not report a wait")
	}
}

// A window that closed while the process was down delays nothing.
func TestExpiredQuotaWindowIsIgnored(t *testing.T) {
	p := &Parser{DataDir: t.TempDir()}
	p.quota.Block(time.Minute, viewLimitReason)
	p.saveQuota()

	// Simulate a restart a day later: write a file whose window has already
	// closed.
	writeQuotaFile(t, p.quotaPath(), quotaFile{Until: time.Now().Add(-time.Hour), Reason: viewLimitReason})

	next := &Parser{DataDir: p.DataDir}
	next.loadQuota()
	if next.viewLimitInForce() {
		t.Error("an expired window was restored and would block the tracker")
	}
}
