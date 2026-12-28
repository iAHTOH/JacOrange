package core

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestRateGateWindow(t *testing.T) {
	var g RateGate
	if g.InForce() {
		t.Fatal("the zero gate is not open")
	}
	if err := g.Err("kinozal"); err != nil {
		t.Fatalf("an open gate reported a wait: %v", err)
	}
	if !g.Until().IsZero() {
		t.Fatalf("an open gate has an end: %v", g.Until())
	}

	if first := g.Block(time.Hour, "daily view limit spent"); !first {
		t.Error("the first sighting should report itself so the explanation is logged once")
	}
	if second := g.Block(time.Hour, "daily view limit spent"); second {
		t.Error("a second sighting logged the explanation again")
	}
	if !g.InForce() {
		t.Fatal("the window did not open")
	}
	err := g.Err("kinozal")
	if err == nil {
		t.Fatal("a closed gate let a request through")
	}
	if !errors.Is(err, ErrRateLimited) {
		t.Errorf("the wait is not recognisable with errors.Is: %v", err)
	}
	var rl *RateLimitedError
	if !errors.As(err, &rl) {
		t.Fatalf("not a RateLimitedError: %T", err)
	}
	if rl.Tracker != "kinozal" || !strings.Contains(err.Error(), "daily view limit") || !strings.Contains(err.Error(), "kinozal") {
		t.Errorf("the error does not name the tracker and the reason: %q", err.Error())
	}
	if time.Until(rl.Until) < 55*time.Minute {
		t.Errorf("the window is too short: %v", time.Until(rl.Until))
	}
}

// A site that says "later" must not be overruled by a shorter window from a
// different code path: the gate ends when the longest block ends.
func TestRateGateNeverShortens(t *testing.T) {
	var g RateGate
	g.Block(10*time.Minute, "long")
	g.Block(time.Second, "short")
	if left := time.Until(g.Until()); left < 9*time.Minute {
		t.Errorf("a shorter block shortened the window to %s", left.Round(time.Second))
	}
}

// Nothing resets a daily cap, so the window has to expire on its own.
func TestRateGateExpires(t *testing.T) {
	var g RateGate
	g.Block(-time.Second, "already over")
	if g.InForce() {
		t.Fatal("an expired window is still in force")
	}
	if err := g.Err("kinozal"); err != nil {
		t.Errorf("an expired window still blocks: %v", err)
	}
	if again := g.Block(time.Minute, "second day"); !again {
		t.Error("after expiry the next sighting should log again")
	}
}

// The window has to survive a restart: a process that forgets the cap was spent
// sends a fresh probe at a site that already said no (kinozal: one restart cost
// a 21-second Cloudflare solve to be told the same thing).
func TestRateGateSnapshotRestore(t *testing.T) {
	var g RateGate
	if until, _ := g.Snapshot(); !until.IsZero() {
		t.Fatalf("an open gate has a snapshot: %v", until)
	}
	g.Block(time.Minute, "daily view limit")
	until, reason := g.Snapshot()
	if until.IsZero() || reason != "daily view limit" {
		t.Fatalf("Snapshot = (%v, %q)", until, reason)
	}

	var restored RateGate
	restored.Restore(until, reason)
	if !restored.InForce() {
		t.Fatal("the restored window is not in force")
	}
	if err := restored.Err("kinozal"); err == nil || !errors.Is(err, ErrRateLimited) {
		t.Errorf("the restored window does not block: %v", err)
	}

	// A file left over from yesterday must not hold the tracker back today.
	var stale RateGate
	stale.Restore(time.Now().Add(-time.Hour), "yesterday")
	if stale.InForce() {
		t.Error("an expired window was restored")
	}
}
