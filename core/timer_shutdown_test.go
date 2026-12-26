package core

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSessionStoreFlushStopsManagedTimer(t *testing.T) {
	dir := t.TempDir()
	store := &SessionStore{
		dir:        dir,
		cache:      map[string]*domainSession{},
		loaded:     map[string]bool{},
		dirty:      map[string]struct{}{},
		flushDelay: time.Hour,
	}
	if err := store.SaveAuth("example.org", "sid=1"); err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	if store.flushTimer == nil || store.flushCancel == nil {
		store.mu.Unlock()
		t.Fatal("dirty save did not arm a managed flush timer")
	}
	store.mu.Unlock()

	store.Flush()

	store.mu.Lock()
	timer, cancel := store.flushTimer, store.flushCancel
	store.mu.Unlock()
	if timer != nil || cancel != nil {
		t.Fatal("Flush did not stop and clear the flush timer")
	}
	if _, err := os.Stat(filepath.Join(dir, "example.org.json")); err != nil {
		t.Fatalf("flushed session file missing: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "example.org.json" {
		t.Fatalf("leftover files after atomic flush: %v", entries)
	}
}

func TestSessionStoreManagedTimerFires(t *testing.T) {
	dir := t.TempDir()
	store := &SessionStore{
		dir:        dir,
		cache:      map[string]*domainSession{},
		loaded:     map[string]bool{},
		dirty:      map[string]struct{}{},
		flushDelay: 10 * time.Millisecond,
	}
	if err := store.SaveAuth("timer.example", "sid=1"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(dir, "timer.example.json")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("managed flush timer never fired")
		}
		time.Sleep(5 * time.Millisecond)
	}
	store.Flush()
}

func TestParserLogFlushStopsManagedTimer(t *testing.T) {
	dir := t.TempDir()
	l := NewParserLog("timer-test", dir, true)
	l.WriteAdded("https://example.org/1", "title")
	l.mu.Lock()
	if l.timer == nil || l.timerCancel == nil {
		l.mu.Unlock()
		t.Fatal("write did not arm a managed flush timer")
	}
	l.mu.Unlock()
	l.Close()
	l.mu.Lock()
	timer, cancel := l.timer, l.timerCancel
	l.mu.Unlock()
	if timer != nil || cancel != nil {
		t.Fatal("Close did not stop and clear the parser log timer")
	}
}

func TestFlushCFAutoStopsManagedTimer(t *testing.T) {
	dir := t.TempDir()
	cfAutoMu.Lock()
	oldMap := cfAutoMap
	oldPath := cfAutoPath
	oldDirty := cfAutoDirty
	oldTimer := cfAutoFlushTmr
	oldCancel := cfAutoFlushCancel
	if oldTimer != nil {
		oldTimer.Stop()
	}
	if oldCancel != nil {
		close(oldCancel)
	}
	cfAutoMap = map[string]time.Time{}
	cfAutoPath = ""
	cfAutoDirty = false
	cfAutoFlushTmr = nil
	cfAutoFlushCancel = nil
	cfAutoMu.Unlock()
	defer func() {
		cfAutoMu.Lock()
		if cfAutoFlushTmr != nil {
			cfAutoFlushTmr.Stop()
		}
		if cfAutoFlushCancel != nil {
			close(cfAutoFlushCancel)
		}
		cfAutoMap = oldMap
		cfAutoPath = oldPath
		cfAutoDirty = oldDirty
		// The previous timer/cancel pair was stopped above; restore it as
		// unarmed so a later Flush cannot close an already-closed channel.
		cfAutoFlushTmr = nil
		cfAutoFlushCancel = nil
		_ = oldTimer
		cfAutoMu.Unlock()
	}()

	SetCFAutoPersistFile(filepath.Join(dir, "cf_auto.json"))
	markDomainCF("cf-timer.example")
	cfAutoMu.RLock()
	timer, cancel := cfAutoFlushTmr, cfAutoFlushCancel
	cfAutoMu.RUnlock()
	if timer == nil || cancel == nil {
		t.Fatal("markDomainCF did not arm a managed timer")
	}
	FlushCFAuto()
	cfAutoMu.RLock()
	timer, cancel = cfAutoFlushTmr, cfAutoFlushCancel
	cfAutoMu.RUnlock()
	if timer != nil || cancel != nil {
		t.Fatal("FlushCFAuto did not stop and clear the timer")
	}
	if _, err := os.Stat(filepath.Join(dir, "cf_auto.json")); err != nil {
		t.Fatalf("cf_auto.json was not written: %v", err)
	}
}
