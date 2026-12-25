package kinozal

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"jacorange/core"
	"jacorange/storage"
)

// The daily view cap belongs to the account, not to the sweep: an on-demand
// search while the cap is in force would spend nothing but produce rows with no
// magnet, so it must not send anything at all. The Fetcher is nil here, so a
// request would panic rather than pass unnoticed.
func TestQuickSearchDoesNotSpendACappedDay(t *testing.T) {
	p := &Parser{}
	p.quota.Block(time.Minute, viewLimitReason)

	added, err := p.QuickSearch(context.Background(), "Микки 17")
	if added != 0 || !errors.Is(err, core.ErrRateLimited) {
		t.Fatalf("QuickSearch = (%d, %v), want a rate-limit wait and no rows", added, err)
	}
	if !strings.Contains(err.Error(), "daily view limit") {
		t.Errorf("the wait does not say what it is waiting for: %q", err.Error())
	}
}

// The cap answering mid-page stops the rest of the batch: the rows already
// resolved keep their magnets, the others are left for a later run and no
// further details request leaves the process.
func TestResolveLiveMagnetsStopsWhenTheCapAnswers(t *testing.T) {
	p := &Parser{}
	p.quota.Block(time.Minute, viewLimitReason)
	items := []storage.TorrentDetails{
		{"url": "https://kinozal.me/details.php?id=1"},
		{"url": "https://kinozal.me/details.php?id=2"},
	}
	p.resolveLiveMagnets(context.Background(), items)
	for i, it := range items {
		if m, _ := it["magnet"].(string); m != "" {
			t.Errorf("row %d got a magnet while the cap is in force: %q", i, m)
		}
	}
}
