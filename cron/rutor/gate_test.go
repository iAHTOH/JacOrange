package rutor

import (
	"context"
	"errors"
	"testing"
	"time"

	"jacorange/core"
)

// A tracker that refused the search page must not be asked again for the whole
// window. The parser short-circuits before it touches the Fetcher — which is
// nil here, so a regression panics instead of silently sending a request.
func TestQuickSearchWaitsOutASearchRefusal(t *testing.T) {
	p := &Parser{}
	if err := p.searchGate.Err("rutor"); err != nil {
		t.Fatalf("an open gate blocked a search: %v", err)
	}
	p.searchGate.Block(time.Minute, "search refused (HTTP 429)")

	added, err := p.QuickSearch(context.Background(), "Дюна")
	if added != 0 || !errors.Is(err, core.ErrRateLimited) {
		t.Fatalf("QuickSearch = (%d, %v), want a rate-limit wait and no rows", added, err)
	}
	// The wait has to name the tracker and the end of the window: that string is
	// what a client-side reader and the log line show.
	if msg := err.Error(); !contains(msg, "rutor") || !contains(msg, "429") {
		t.Errorf("the wait does not name the tracker and the reason: %q", msg)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
