package core

import (
	"errors"
	"fmt"
	"sync"
	"time"
)

// Tracker-side limits.
//
// A tracker that says "no" is not a parser fault and not an empty answer: it
// is a wait. Three shapes turn up here and they all end the same way — stop
// asking until the window closes, then try again:
//
//   - kinozal's daily view cap (a quota that resets on its own),
//   - a 429 or a refused 503 on a search page,
//   - nnmclub refusing .torrent downloads when they come too fast.
//
// The alternative — knocking anyway — is what the parsers used to do: kinozal
// spent ~800 pointless requests against a cap that answers identically for
// every row (measured 2026-11-13: fetched=1250 failed=842). So the window lives
// in a gate the parser consults *before* sending anything, and it is shared by
// every path that talks to the tracker: a sweep, an on-demand search from a
// client, a manual /cron call all see the same window.

// ErrRateLimited is the sentinel for "this process is waiting out a tracker's
// own limit". Callers test it with errors.Is and treat the result as a wait,
// not a failure.
var ErrRateLimited = errors.New("tracker rate limit in force")

// RateLimitedError names the tracker, why it is waiting and until when.
type RateLimitedError struct {
	Tracker string
	Reason  string
	Until   time.Time
}

func (e *RateLimitedError) Error() string {
	reason := e.Reason
	if reason == "" {
		reason = "rate limit"
	}
	tracker := e.Tracker
	if tracker == "" {
		tracker = "tracker"
	}
	left := time.Until(e.Until).Round(time.Second)
	if left < 0 {
		left = 0
	}
	return fmt.Sprintf("%s: waiting for %s to lift — next attempt after %s (%s left)",
		tracker, reason, e.Until.Format("15:04:05"), left)
}

func (e *RateLimitedError) Unwrap() error { return ErrRateLimited }

// RateGate is the window itself. The zero value is a gate that is open, so a
// parser can embed one without wiring: `var gate RateGate`.
type RateGate struct {
	mu     sync.Mutex
	until  time.Time
	reason string
}

// Block closes the gate for d. It reports whether this was the first sighting —
// the caller logs the explanation then and not once per row, because a cap that
// answers the same way for 800 rows would otherwise fill the log with it.
//
// A shorter window than the one already in force never shortens it: the site
// said "later", not "sooner".
func (g *RateGate) Block(d time.Duration, reason string) (firstSighting bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	firstSighting = !now.Before(g.until)
	if until := now.Add(d); until.After(g.until) {
		g.until = until
		g.reason = reason
	}
	return firstSighting
}

// Err reports the wait as an error, or nil while the gate is open. It returns
// an error rather than a bool on purpose: "we were told to stop" and "go ahead"
// must not be confusable by a caller, which is exactly how the parsers used to
// read a limited page as an ordinary one and carry on.
func (g *RateGate) Err(tracker string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !time.Now().Before(g.until) {
		return nil
	}
	return &RateLimitedError{Tracker: tracker, Reason: g.reason, Until: g.until}
}

// Snapshot returns the window as (until, reason) for a caller that keeps it
// across a restart. A gate that is open returns the zero time.
func (g *RateGate) Snapshot() (time.Time, string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !time.Now().Before(g.until) {
		return time.Time{}, ""
	}
	return g.until, g.reason
}

// Restore reopens a window saved by Snapshot. A time that has already passed is
// ignored, so a stale file cannot hold a tracker back.
func (g *RateGate) Restore(until time.Time, reason string) {
	if until.IsZero() || !time.Now().Before(until) {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if until.After(g.until) {
		g.until = until
		g.reason = reason
	}
}

// InForce reports whether the gate is closed right now.
func (g *RateGate) InForce() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return time.Now().Before(g.until)
}

// Until returns the end of the window, or the zero time while the gate is open.
func (g *RateGate) Until() time.Time {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !time.Now().Before(g.until) {
		return time.Time{}
	}
	return g.until
}
