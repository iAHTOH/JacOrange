package kinozal

import (
	"context"
	"testing"
	"time"

	"jacorange/app"
	"jacorange/internal/teststore"
)

// The daily cap window outlives the process in the database: a restart at noon
// must not send a fresh probe at a site that has already spent its day.
func TestQuotaWindowSurvivesARestart(t *testing.T) {
	db := teststore.New(app.DefaultConfig(), t.TempDir())
	first := &Parser{DB: db, DataDir: t.TempDir()}
	first.noteViewLimit()

	second := &Parser{DB: db, DataDir: first.DataDir}
	second.loadQuota()
	if !second.viewLimitInForce() {
		t.Fatal("the restarted parser lost the window: the cap would be probed again")
	}
	if err := second.viewLimitErr(); err == nil {
		t.Error("the restored window does not report a wait")
	}
}

// A window that closed while the process was down delays nothing.
func TestExpiredQuotaWindowIsIgnored(t *testing.T) {
	db := teststore.New(app.DefaultConfig(), t.TempDir())
	if err := db.BlockQuota(context.Background(), trackerName, time.Now().Add(-time.Hour), viewLimitReason); err != nil {
		t.Fatal(err)
	}
	next := &Parser{DB: db, DataDir: t.TempDir()}
	next.loadQuota()
	if next.viewLimitInForce() {
		t.Error("an expired window was restored and would block the tracker")
	}
}
