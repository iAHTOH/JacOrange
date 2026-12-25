package doc

import (
	"html"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

// The set is discovered from the directory: one file is one document, its
// position and address come from the name. A new document must appear without
// touching any registry.
func TestListIsDiscoveredFromFiles(t *testing.T) {
	list := List()
	if len(list) == 0 {
		t.Fatal("no documents found")
	}
	found := false
	for _, d := range list {
		if d.Slug == "database" {
			found = true
			if d.Title != "База данных" {
				t.Errorf("title = %q, want the first `# ` line of the file", d.Title)
			}
		}
		if d.Order < 0 {
			t.Errorf("%s: order = %d", d.Slug, d.Order)
		}
	}
	if !found {
		t.Fatalf("doc/01-database.md is not in the list: %v", Slugs())
	}
	if First() != "database" {
		t.Errorf("First() = %q, want the numbered-first document", First())
	}
}

// The table of contents and the anchors are built from one pass over the
// document, so a link in the contents can never point at a heading that is not
// there. This pins that: every toc entry has an id in the HTML, and every h2/h3
// has an entry.
func TestTableOfContentsMatchesAnchors(t *testing.T) {
	r, err := Render("database")
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if len(r.TOC) < 10 {
		t.Fatalf("toc has %d entries — the contents marker is not being filled in", len(r.TOC))
	}
	if strings.Contains(r.HTML, tocPlaceholder) {
		t.Error("the toc placeholder survived into the output")
	}
	if strings.Contains(r.HTML, tocMarker) {
		t.Error("the toc marker survived into the output")
	}
	if !strings.Contains(r.HTML, `class="doc-toc"`) {
		t.Error("no table of contents in the output")
	}

	ids := map[string]bool{}
	for _, m := range regexp.MustCompile(`<h[1-6] id="([^"]+)"`).FindAllStringSubmatch(r.HTML, -1) {
		ids[html.UnescapeString(m[1])] = true
	}
	for _, h := range r.TOC {
		if !ids[h.ID] {
			t.Errorf("toc entry %q points at #%s, which no heading has", h.Title, h.ID)
		}
		// The contents must link to exactly the anchor the heading carries.
		href := `<a href="#` + html.EscapeString(url.PathEscape(h.ID)) + `">` +
			html.EscapeString(h.Title) + `</a>`
		if !strings.Contains(r.HTML, href) {
			t.Errorf("table of contents is missing %s", href)
		}
	}
	// Every h2/h3 in the body is listed, except the contents' own title.
	for _, m := range regexp.MustCompile(`<h([23]) id="([^"]+)"`).FindAllStringSubmatch(r.HTML, -1) {
		id := html.UnescapeString(m[2])
		if id == "содержание" {
			continue
		}
		found := false
		for _, h := range r.TOC {
			if h.ID == id {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("heading h%s #%s is not in the table of contents", m[1], id)
		}
	}
}

// Anchors are lower-case letters, digits and single dashes: what a reader can
// paste into a URL and what GitHub would give the same heading.
func TestAnchorsAreSlugs(t *testing.T) {
	r, err := Render("database")
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	slug := regexp.MustCompile(`^[\p{L}\p{Nd}]+(?:-[\p{L}\p{Nd}]+)*$`)
	for _, h := range r.TOC {
		if !slug.MatchString(h.ID) {
			t.Errorf("heading %q has anchor %q, which is not a slug", h.Title, h.ID)
		}
	}
	// The numbered sections keep their number, so #7-размеры-и-рост is stable.
	found := false
	for _, h := range r.TOC {
		if h.ID == "7-размеры-и-рост" {
			found = true
		}
	}
	if !found {
		t.Errorf("no anchor #7-размеры-и-рост in the contents: %v", r.TOC)
	}
}

// A heading is a link target as well as text: the `#` next to it is the
// affordance a reader clicks to copy the address of a section.
func TestHeadingsCarryAClickableAnchor(t *testing.T) {
	r, err := Render("database")
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if !strings.Contains(r.HTML, `<a class="doc-anchor" href="#`) {
		t.Error("headings have no anchor links")
	}
}

// The contents is a nested list, and a stray </li> is a visible glitch in every
// browser: the tags in it have to balance.
func TestTableOfContentsIsBalanced(t *testing.T) {
	r, err := Render("database")
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	toc := regexp.MustCompile(`(?s)<nav class="doc-toc".*?</nav>`).FindString(r.HTML)
	if toc == "" {
		t.Fatal("no table of contents")
	}
	for _, tag := range []string{"ol", "li"} {
		open := strings.Count(toc, "<"+tag+">") + strings.Count(toc, "<"+tag+" ")
		close := strings.Count(toc, "</"+tag+">")
		if open != close {
			t.Errorf("%s: %d open, %d closed in\n%s", tag, open, close, toc)
		}
	}
	// A nested list lives inside its item: `</ol></li>` closes both.
	if strings.Contains(toc, "</li></li>") {
		t.Errorf("stray </li> in the table of contents:\n%s", toc)
	}
}

func TestRenderUnknownDocument(t *testing.T) {
	if _, err := Render("no-such-doc"); err == nil {
		t.Fatal("an unknown slug rendered successfully")
	}
}

// Raw HTML in a document must not reach the page: the sources are ours, but a
// renderer that cannot emit a tag cannot be tricked into emitting one.
func TestMarkdownDoesNotEmitRawHTML(t *testing.T) {
	r, err := renderDocument(Doc{Slug: "x", Title: "x"}, "# x\n\n<script>alert(1)</script>\n")
	if err != nil {
		t.Fatalf("renderDocument: %v", err)
	}
	if strings.Contains(r.HTML, "<script>") {
		t.Errorf("raw HTML was not escaped:\n%s", r.HTML)
	}
}

// The same document rendered twice must be byte-identical: the second call is
// served from the cache, and the cache is what the page actually gets.
func TestRenderIsCached(t *testing.T) {
	a, err := Render("database")
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	b, err := Render("database")
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if a.HTML != b.HTML || len(a.TOC) != len(b.TOC) {
		t.Error("the cached rendering differs from the first one")
	}
}
