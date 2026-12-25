package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Every page must point its tab icon at the small icons, not at the full-size
// logo: the logo is 2048x2048 and weighs ~876 KB, and a browser fetches it for
// a 16x16 favicon.
func TestPagesUseSmallFavicons(t *testing.T) {
	for _, p := range pages {
		body := readWWW(t, p)
		if strings.Contains(body, `rel="icon" type="image/png" href="./img/jacorange.png"`) {
			t.Errorf("%s: favicon points at the 876 KB logo", p)
		}
		for _, want := range []string{
			`rel="icon" type="image/x-icon" href="./img/favicon.ico"`,
			`rel="icon" type="image/png" sizes="32x32" href="./img/icon-32.png"`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: missing %s", p, want)
			}
		}
	}
}

// A redesign swaps the icons in place, under names that carry no content hash.
// Branding must therefore revalidate (no-cache + 304) instead of sitting in the
// browser for a day, while tracker icons keep the long cache: their file names
// follow the tracker, not the picture.
func TestBrandingCachePolicy(t *testing.T) {
	s := &Server{}
	for _, name := range []string{"img/favicon.ico", "img/icon-32.png", "img/icon-192.png", "img/jacorange.png"} {
		w := httptest.NewRecorder()
		s.serveStaticBytes(w, httptest.NewRequest(http.MethodGet, "/"+name, nil), name, []byte("x"), buildTime)
		if got := w.Header().Get("Cache-Control"); got != "no-cache" {
			t.Errorf("%s: Cache-Control = %q, want no-cache", name, got)
		}
	}
	w := httptest.NewRecorder()
	s.serveStaticBytes(w, httptest.NewRequest(http.MethodGet, "/img/ico/rutor.ico", nil), "img/ico/rutor.ico", []byte("x"), buildTime)
	if got := w.Header().Get("Cache-Control"); !strings.Contains(got, "max-age=86400") {
		t.Errorf("tracker icon: Cache-Control = %q, want the day-long cache", got)
	}
}
