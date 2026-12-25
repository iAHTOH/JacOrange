package server

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The dark palette is a table of CSS variables (web/app.src.css) that every
// colour utility reads, so the usual way to get the theme wrong is not a typo
// but a ramp that means the wrong thing: `dark:text-indigo-100` is light copy
// only while a ramp runs pale (50) → deep (950). Flipping the low end turns the
// headings of a dark card into the colour of the card itself — 2.0.4 shipped
// exactly that on /stats, and neither `go build` nor a rendered page says a
// word about it.
//
// Two invariants keep it honest: every family a page names has a ramp, and
// every shade a page uses for text stays readable on the surface it sits on.

// darkPalette reads --c-<family>-<shade> out of the `:root.dark` blocks of the
// compiled stylesheet — the values a `dark:` utility, and a plain one, resolve
// to while the theme is dark.
func darkPalette(t *testing.T, css string) map[string][3]float64 {
	t.Helper()
	decl := regexp.MustCompile(`--c-([a-z]+)-(\d+):\s*(\d+) (\d+) (\d+)`)
	pal := map[string][3]float64{}
	for at := 0; ; {
		i := strings.Index(css[at:], ":root.dark{")
		if i < 0 {
			break
		}
		i += at
		end := strings.Index(css[i:], "}")
		if end < 0 {
			t.Fatal("app.css: unterminated :root.dark block")
		}
		for _, m := range decl.FindAllStringSubmatch(css[i:i+end], -1) {
			var rgb [3]float64
			for k := 0; k < 3; k++ {
				v, err := strconv.Atoi(m[3+k])
				if err != nil {
					t.Fatalf("app.css: bad palette value %q", m[0])
				}
				rgb[k] = float64(v)
			}
			pal[m[1]+"-"+m[2]] = rgb
		}
		at = i + end
	}
	if len(pal) == 0 {
		t.Fatal("app.css declares no --c-* palette in :root.dark — rerun ./build_css.sh")
	}
	return pal
}

func TestThemePaletteCoversEveryColourUtility(t *testing.T) {
	css := readWWW(t, "assets/app.css")

	// Declared palette variables, expected once per theme block (light and dark).
	declared := map[string]int{}
	for _, m := range regexp.MustCompile(`--c-([a-z]+)-(\d+):`).FindAllStringSubmatch(css, -1) {
		declared[m[1]+"-"+m[2]]++
	}
	if len(declared) == 0 {
		t.Fatal("app.css declares no --c-* palette variables — rerun ./build_css.sh")
	}

	for _, m := range regexp.MustCompile(`var\(--c-([a-z]+)-(\d+)\)`).FindAllStringSubmatch(css, -1) {
		if name := m[1] + "-" + m[2]; declared[name] != 2 {
			t.Errorf("--c-%s is used by a utility but declared %d time(s), expected 2 (light + :root.dark)", name, declared[name])
		}
	}

	families := map[string]bool{}
	for name := range declared {
		families[strings.SplitN(name, "-", 2)[0]] = true
	}
	// Tailwind colour utilities, with or without preceding variants
	// (`dark:hover:bg-gray-700`), naming a family and a shade.
	colour := regexp.MustCompile(`dark:(?:[a-z-]+:)*(?:bg|text|border|divide|from|via|to|ring|ring-offset|shadow|fill|stroke|placeholder|outline|decoration|accent|caret)-([a-z]+)-\d{2,3}`)
	for _, p := range pages {
		for _, m := range colour.FindAllStringSubmatch(readWWW(t, p), -1) {
			if !families[m[1]] {
				t.Errorf("%s: %q uses colour family %q, which the dark palette does not map (web/app.src.css)", p, m[0], m[1])
			}
		}
	}

	// Tokens the pages write by hand — inline <style> blocks and the JS that
	// builds the health pills and the schedule rows.
	known := map[string]bool{}
	for _, m := range regexp.MustCompile(`--([a-z0-9-]+)\s*:`).FindAllStringSubmatch(css, -1) {
		known[m[1]] = true
	}
	token := regexp.MustCompile(`var\(--([a-z0-9-]+)`)
	for _, p := range append(pages, "login.html") {
		for _, m := range token.FindAllStringSubmatch(readWWW(t, p), -1) {
			if !known[m[1]] {
				t.Errorf("%s: var(--%s) is not declared in app.css", p, m[1])
			}
		}
	}
}

// The card surface every list, table and panel in the dark theme is drawn on.
var darkCard = [3]float64{25, 27, 28}

func TestDarkThemeTextIsReadable(t *testing.T) {
	pal := darkPalette(t, readWWW(t, "assets/app.css"))

	classAttr := regexp.MustCompile(`class="([^"]*)"`)
	// text-white / text-black are Tailwind's own and carry no shade.
	textUtil := regexp.MustCompile(`^(dark:)?text-(white|black|[a-z]+)(?:-(\d{2,3}))?(?:/(\d+))?$`)
	bgUtil := regexp.MustCompile(`^dark:bg-(white|black|[a-z]+)(?:-(\d{2,3}))?(?:/(\d+))?$`)

	colour := func(family, shade string) ([3]float64, bool) {
		switch family {
		case "white":
			return [3]float64{255, 255, 255}, true
		case "black":
			return [3]float64{}, true
		}
		rgb, ok := pal[family+"-"+shade]
		return rgb, ok
	}
	alpha := func(s string) float64 {
		if s == "" {
			return 1
		}
		v, err := strconv.Atoi(s)
		if err != nil {
			return 1
		}
		return float64(v) / 100
	}

	checked := 0
	for _, p := range pages {
		body := readWWW(t, p)
		for _, attr := range classAttr.FindAllStringSubmatchIndex(body, -1) {
			classes := strings.Fields(body[attr[2]:attr[3]])
			line := strings.Count(body[:attr[0]], "\n") + 1

			var fg [3]float64
			var fgName string
			found := false
			surface := darkCard
			skip := false
			for _, c := range classes {
				if m := bgUtil.FindStringSubmatch(c); m != nil {
					rgb, ok := colour(m[1], m[2])
					if !ok {
						continue
					}
					if m[3] == "" && m[1] == "white" {
						skip = true // a light chip: dark text on it is intended
					}
					if sh, err := strconv.Atoi(m[2]); err == nil && sh <= 300 {
						skip = true // a tinted, still-light chip
					}
					surface = blend(rgb, alpha(m[3]), darkCard)
				}
				// Only the resting colour counts: dark:hover:text-… is another state.
				m := textUtil.FindStringSubmatch(c)
				if m == nil || (m[3] == "" && m[2] != "white" && m[2] != "black") {
					continue
				}
				shade := m[3]
				if sh, err := strconv.Atoi(shade); err == nil && sh > 500 {
					continue // deep shades are borders and decoration, not copy
				}
				rgb, ok := colour(m[2], shade)
				if !ok {
					continue
				}
				// A dark: variant wins over the base class; both read the same
				// variable in the dark theme, so the last one in the list is the
				// one that painted.
				if m[1] == "dark:" || !found {
					fg, fgName, found = blend(rgb, alpha(m[4]), surface), c, true
				}
			}
			if skip || !found {
				continue
			}
			checked++
			if ratio := contrast(fg, surface); ratio < 4.5 {
				t.Errorf("%s:%d: %s is %.1f:1 on its dark surface (need 4.5) — check the ramp in web/app.src.css",
					p, line, fgName, ratio)
			}
		}
	}
	if checked < 100 {
		t.Fatalf("only %d text utilities checked — the scanner stopped matching the pages", checked)
	}
}

func blend(fg [3]float64, a float64, bg [3]float64) [3]float64 {
	var out [3]float64
	for i := range out {
		out[i] = fg[i]*a + bg[i]*(1-a)
	}
	return out
}

func luminance(c [3]float64) float64 {
	lin := func(v float64) float64 {
		v /= 255
		if v <= 0.04045 {
			return v / 12.92
		}
		return math.Pow((v+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(c[0]) + 0.7152*lin(c[1]) + 0.0722*lin(c[2])
}

func contrast(a, b [3]float64) float64 {
	la, lb := luminance(a), luminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}
