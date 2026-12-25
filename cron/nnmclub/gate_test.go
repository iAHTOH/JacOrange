package nnmclub

import (
	"context"
	"errors"
	"testing"
	"time"

	"jacorange/core"
	"jacorange/storage"
)

// nnmclub refuses .torrent downloads (503) when they come too fast. The window
// is shared: a client query that arrives while it is open must not send another
// page of downloads into a tracker that is already refusing them. The Fetcher
// is nil here, so a request would panic.
func TestQuickSearchWaitsOutARefusedDownload(t *testing.T) {
	p := &Parser{}
	p.dlGate.Block(time.Minute, "download refused (HTTP 503)")

	added, err := p.QuickSearch(context.Background(), "Микки 17")
	if added != 0 || !errors.Is(err, core.ErrRateLimited) {
		t.Fatalf("QuickSearch = (%d, %v), want a rate-limit wait and no rows", added, err)
	}
	if !contains(err.Error(), "nnmclub") {
		t.Errorf("the wait does not name the tracker: %q", err.Error())
	}
}

// A page cut short by a refusal leaves the records in the shape saveTorrents
// expects: the download id is a scratch key and must not survive, whatever
// happened to the row.
func TestResolveLiveMagnetsStripsTheScratchKey(t *testing.T) {
	p := &Parser{}
	p.dlGate.Block(time.Minute, "download refused (HTTP 503)")
	items := []storage.TorrentDetails{
		{"_dl": "111", "title": "a"},
		{"_dl": "222", "title": "b"},
	}
	p.resolveLiveMagnets(context.Background(), items)
	for i, it := range items {
		if _, ok := it["_dl"]; ok {
			t.Errorf("row %d kept the download id", i)
		}
		if m, _ := it["magnet"].(string); m != "" {
			t.Errorf("row %d got a magnet while downloads were refused: %q", i, m)
		}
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
