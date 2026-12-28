package core

import (
	"strings"
	"testing"
)

// A tracker mints the announce URL per account. Whatever the credential is
// called, it must not survive into something jacorange republishes.
func TestCleanAnnounceURLDropsCredentials(t *testing.T) {
	cases := []struct {
		name string
		in   string
		leak string // must not appear in the result
		want string
	}{
		{
			name: "mazepa uk",
			in:   "https://mazepa.to/bt/announce.php?uk=VTO8207UF2e",
			leak: "VTO8207UF2e",
			want: "https://mazepa.to/bt/announce.php",
		},
		{
			name: "rutracker pk",
			in:   "http://bt.t-ru.org/ann?pk=8f3c1a2b4d5e6f708192a3b4c5d6e7f8",
			leak: "8f3c1a2b4d5e6f708192a3b4c5d6e7f8",
			want: "http://bt.t-ru.org/ann",
		},
		{
			name: "nnmclub passkey named param",
			in:   "https://nnm-club.me/bt/announce.php?passkey=deadbeef",
			leak: "deadbeef",
			want: "https://nnm-club.me/bt/announce.php",
		},
		{
			name: "hex token in the path",
			in:   "https://tracker.example/announce/0123456789abcdef0123456789abcdef",
			leak: "0123456789abcdef0123456789abcdef",
			want: "https://tracker.example/announce",
		},
		{
			name: "userinfo",
			in:   "https://user:secret@tracker.example/announce",
			leak: "secret",
			want: "https://tracker.example/announce",
		},
		{
			name: "neutral query parameter survives",
			in:   "https://tracker.example/announce?passkey=abc123&x=keep",
			leak: "abc123",
			want: "https://tracker.example/announce?x=keep",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := CleanAnnounceURL(c.in)
			if strings.Contains(got, c.leak) {
				t.Errorf("credential %q leaked into %q", c.leak, got)
			}
			if got != c.want {
				t.Errorf("CleanAnnounceURL(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

// Announce URLs that are not usable must not come back as garbage.
func TestCleanAnnounceURLEmptyForJunk(t *testing.T) {
	for _, in := range []string{"", "   ", "javascript:alert(1)", "not a url", "https://"} {
		if got := CleanAnnounceURL(in); got != "" {
			t.Errorf("CleanAnnounceURL(%q) = %q, want empty", in, got)
		}
	}
}

// Only open trackers may be promoted into the DHT; an unknown host is private
// by default, because the cost of the other mistake is an account.
func TestIsPublicAnnounceDenyByDefault(t *testing.T) {
	public := []string{
		"udp://tracker.opentrackr.org:1337/announce",
		"http://bt.t-ru.org/ann",
		"udp://open.stealth.si:80/announce",
		"https://sub.tracker.torrent.eu.org/announce",
	}
	for _, u := range public {
		if !IsPublicAnnounce(u) {
			t.Errorf("IsPublicAnnounce(%q) = false, want true", u)
		}
	}
	private := []string{
		"https://rutracker.org/ann?uk=abc",
		"https://kinozal.tv/ann",
		"https://nnm-club.me/announce.php",
		"http://kinozal.info/torrent/announce",
		"https://totally-unknown-tracker.example/announce",
		"",
	}
	for _, u := range private {
		if !IsPrivateAnnounce(u) {
			t.Errorf("IsPrivateAnnounce(%q) = false, want true", u)
		}
	}
}

func TestPublicAnnouncesFiltersAndDedups(t *testing.T) {
	in := []string{
		"udp://tracker.opentrackr.org:1337/announce",
		"udp://tracker.opentrackr.org:1337/announce",
		"https://rutracker.org/ann?uk=secret",
		"",
		"http://bt.t-ru.org/ann?pk=0123456789abcdef0123456789abcdef",
		"http://bt.t-ru.org/ann?pk=0123456789abcdef0123456789abcdef",
	}
	got := PublicAnnounces(in)
	if len(got) != 2 {
		t.Fatalf("PublicAnnounces = %v, want 2 entries", got)
	}
	for _, u := range got {
		if strings.Contains(u, "secret") || strings.Contains(u, "0123456789abcdef") {
			t.Errorf("credential leaked: %q", u)
		}
		if !IsPublicAnnounce(u) {
			t.Errorf("non-public announce kept: %q", u)
		}
	}
}

func TestAnnounceHasCredential(t *testing.T) {
	if !AnnounceHasCredential("https://mazepa.to/bt/announce.php?uk=VTO8207UF2e") {
		t.Error("uk= was not detected as a credential")
	}
	if AnnounceHasCredential("http://bt.t-ru.org/ann") {
		t.Error("clean announce reported as carrying a credential")
	}
}
