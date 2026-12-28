package core

import (
	"strings"
	"testing"
)

func TestWithFallbackAnnounces(t *testing.T) {
	const hash = "705850c94f7d9a3130ad3cf813f3b2ba7543c9be"
	bare := "magnet:?xt=urn:btih:" + hash
	got := WithFallbackAnnounces(bare, "nnmclub")
	for _, want := range []string{
		"tr=http%3A%2F%2Fbt.searchtor.to%2Fannounce",
		"tr=http%3A%2F%2Fbt02.nnm-club.cc%3A2710%2Fannounce",
		"tr=http%3A%2F%2Ftracker.internetwarriors.net%3A1337%2Fannounce",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("WithFallbackAnnounces(%q) = %q, missing %q", bare, got, want)
		}
	}
	full := "magnet:?xt=urn:btih:" + hash + "&tr=http%3A%2F%2Fown.example%2Fannounce"
	if got := WithFallbackAnnounces(full, "nnmclub"); got != full {
		t.Errorf("magnet with its own trackers was rewritten: %q", got)
	}
	if got := WithFallbackAnnounces(bare, "uztracker"); got != bare {
		t.Errorf("unknown tracker got fallback trackers: %q", got)
	}
	if got := FallbackAnnouncesForTrackers("uztracker, nnmclub"); len(got) == 0 {
		t.Error("merged trackerName did not yield nnmclub fallback announces")
	}
}
