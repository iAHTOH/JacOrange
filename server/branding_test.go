package server

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

// Every page must advertise the icon set the same way: the SVG first (modern
// browsers), then the ico, then the small PNGs, plus the 180x180 apple touch
// icon. The full-size logo is not an icon: it used to be linked as one and the
// browser fetched 876 KB for a 16x16 tab.
func TestPagesAdvertiseTheIconSet(t *testing.T) {
	for _, p := range pages {
		body := readWWW(t, p)
		if strings.Contains(body, `rel="icon" type="image/png" href="./img/jacorange.png"`) {
			t.Errorf("%s: favicon points at the full-size logo", p)
		}
		for _, want := range []string{
			`rel="icon" type="image/svg+xml" href="./img/favicon.svg"`,
			`rel="icon" type="image/x-icon" href="./img/favicon.ico"`,
			`rel="icon" type="image/png" sizes="32x32" href="./img/icon-32.png"`,
			`rel="apple-touch-icon" sizes="180x180" href="./img/apple-touch-icon.png"`,
		} {
			if strings.Count(body, want) != 1 {
				t.Errorf("%s: expected exactly one %s", p, want)
			}
		}
	}
}

var iconLinkRe = regexp.MustCompile(`(?:rel="(?:icon|apple-touch-icon|manifest)"[^>]*href="|"src":\s*")\./([^"]+)"`)

// Every icon a page or the manifest points at must exist in the bundle, be
// small (an icon is not a photograph) and carry the right extension, so a
// rebrand cannot leave a dangling link behind.
func TestIconFilesArePresentAndTiny(t *testing.T) {
	refs := map[string]bool{}
	for _, p := range pages {
		for _, m := range iconLinkRe.FindAllStringSubmatch(readWWW(t, p), -1) {
			refs[m[1]] = true
		}
	}
	for _, m := range iconLinkRe.FindAllStringSubmatch(readWWW(t, "manifest.json"), -1) {
		refs[m[1]] = true
	}
	if len(refs) == 0 {
		t.Fatal("no icon references found")
	}
	for ref := range refs {
		st, err := fs.Stat(staticFS(), ref)
		if err != nil {
			t.Errorf("%s: referenced but not in the bundle: %v", ref, err)
			continue
		}
		if st.Size() > 64*1024 {
			t.Errorf("%s: %d bytes — too heavy for an icon", ref, st.Size())
		}
	}
}

// A redesign swaps the icons in place, under names that carry no content hash.
// Branding must therefore revalidate (no-cache + 304) instead of sitting in the
// browser for a day, while tracker icons keep the long cache: their file names
// follow the tracker, not the picture.
func TestBrandingCachePolicy(t *testing.T) {
	s := &Server{}
	for _, name := range []string{
		"img/favicon.ico", "img/favicon.svg", "img/icon-32.png", "img/icon-192.png",
		"img/apple-touch-icon.png", "img/jacorange.png",
	} {
		w := httptest.NewRecorder()
		s.serveStaticBytes(w, httptest.NewRequest(http.MethodGet, "/"+name, nil), name, []byte("x"), buildTime)
		if got := w.Header().Get("Cache-Control"); got != "no-cache" {
			t.Errorf("%s: Cache-Control = %q, want no-cache", name, got)
		}
	}
	w := httptest.NewRecorder()
	s.serveStaticBytes(w, httptest.NewRequest(http.MethodGet, "/img/ico/kinozal.ico", nil), "img/ico/kinozal.ico", []byte("x"), buildTime)
	if got := w.Header().Get("Cache-Control"); !strings.Contains(got, "max-age=86400") {
		t.Errorf("tracker icon: Cache-Control = %q, want the day-long cache", got)
	}
}
