// Package doc carries the project documentation: Russian markdown files in
// this directory, embedded into the binary and rendered by the /docs page.
//
// One file is one document. The name gives the slug and the order:
//
//	NN-slug.md   →   slug "slug", position NN, title from the first `# `
//
// so adding a document means adding a file — no registry to edit. The body may
// contain a `<!-- toc -->` line: it is replaced by a table of contents built
// from the headings, which is why the anchors of two places can never drift
// apart (both come from the same pass over the parsed document).
//
// Links to a sibling document are written as a file name (`02-search.md`) and
// rewritten to the page address (`/docs?doc=search`) so the same text works in
// the repository and in the web UI.
package doc

import (
	"bytes"
	"embed"
	"fmt"
	"html"
	"io/fs"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

//go:embed *.md
var files embed.FS

// Doc is one document of the documentation set.
type Doc struct {
	Slug  string `json:"slug"`
	Title string `json:"title"`
	Order int    `json:"-"`
	file  string
}

// Heading is one entry of the table of contents. Levels are 2 and 3: a
// document's own title is level 1 and is never part of its contents.
type Heading struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Level int    `json:"level"`
}

// Rendered is a document as the page shows it: the markdown turned into HTML,
// the headings it can jump to, and the anchors those headings answer to.
type Rendered struct {
	Slug  string    `json:"slug"`
	Title string    `json:"title"`
	HTML  string    `json:"html"`
	TOC   []Heading `json:"toc"`
}

const (
	// tocMarker is what a document's own text may contain to place the table
	// of contents. It is replaced before parsing, so the marker never has to
	// survive as markup: raw HTML is deliberately off in the renderer.
	tocMarker = "<!-- toc -->"

	// tocPlaceholder is the paragraph the marker is turned into. A word that
	// cannot occur in the documents themselves, so the replacement is exact.
	tocPlaceholder = "JACORANGEDOCTOCPLACEHOLDER"
)

var (
	parseOnce sync.Once
	docsList  []Doc
	bySlug    map[string]Doc

	renderMu    sync.Mutex
	renderCache = map[string]Rendered{}
)

// List returns the documents in the order they should be shown.
func List() []Doc {
	load()
	out := make([]Doc, len(docsList))
	copy(out, docsList)
	return out
}

// Slugs returns the document identifiers in display order.
func Slugs() []string {
	load()
	out := make([]string, 0, len(docsList))
	for _, d := range docsList {
		out = append(out, d.Slug)
	}
	return out
}

// First returns the slug of the document to open when none was named.
func First() string {
	load()
	if len(docsList) == 0 {
		return ""
	}
	return docsList[0].Slug
}

func load() {
	parseOnce.Do(func() {
		entries, err := fs.ReadDir(files, ".")
		if err != nil {
			return
		}
		bySlug = map[string]Doc{}
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || !strings.HasSuffix(name, ".md") {
				continue
			}
			// NN-slug.md → order NN, slug "slug". A file without the numeric
			// prefix is still a document; it just sorts after the numbered ones.
			order := 1000
			base := strings.TrimSuffix(name, ".md")
			if i := strings.IndexByte(base, '-'); i > 0 {
				if n, err := strconv.Atoi(base[:i]); err == nil {
					order = n
					base = base[i+1:]
				}
			}
			slug := strings.TrimSpace(strings.ToLower(base))
			if slug == "" {
				continue
			}
			d := Doc{Slug: slug, Title: slug, Order: order, file: name}
			if src, err := fs.ReadFile(files, name); err == nil {
				d.Title = firstHeading(string(src), slug)
			}
			if _, dup := bySlug[slug]; dup {
				continue
			}
			bySlug[slug] = d
			docsList = append(docsList, d)
		}
		sort.SliceStable(docsList, func(i, j int) bool {
			if docsList[i].Order != docsList[j].Order {
				return docsList[i].Order < docsList[j].Order
			}
			return docsList[i].Slug < docsList[j].Slug
		})
		// Titles are what the navigation shows, and they come from the file.
		for _, d := range docsList {
			bySlug[d.Slug] = d
		}
	})
}

// firstHeading reads the `# Title` line of a document, falling back to the
// slug when the file has none (or is unreadable).
func firstHeading(src, fallback string) string {
	for _, line := range strings.Split(src, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "# ") {
			if t := strings.TrimSpace(line[2:]); t != "" {
				return t
			}
		}
	}
	return fallback
}

// Render turns one document into HTML with anchors and a table of contents.
// The result is cached: the sources are embedded at build time and never change
// while the process runs.
func Render(slug string) (Rendered, error) {
	load()
	d, ok := bySlug[slug]
	if !ok {
		return Rendered{}, fmt.Errorf("doc: no document %q", slug)
	}
	renderMu.Lock()
	if r, ok := renderCache[slug]; ok {
		renderMu.Unlock()
		return r, nil
	}
	renderMu.Unlock()

	src, err := fs.ReadFile(files, d.file)
	if err != nil {
		return Rendered{}, err
	}
	r, err := renderDocument(d, string(src))
	if err != nil {
		return Rendered{}, err
	}
	renderMu.Lock()
	renderCache[slug] = r
	renderMu.Unlock()
	return r, nil
}

func renderDocument(d Doc, src string) (Rendered, error) {
	md := goldmark.New(
		goldmark.WithExtensions(extension.GFM),
		// Raw HTML stays disabled: the documents are ours, but a renderer that
		// cannot emit a tag cannot be tricked into emitting one either.
		goldmark.WithRendererOptions(
			renderer.WithNodeRenderers(util.Prioritized(&anchorRenderer{}, 100)),
		),
	)

	// The marker becomes a paragraph of its own, so the table of contents can
	// be substituted into the rendered HTML once the headings are known.
	withPlaceholder := strings.Replace(src, tocMarker, tocPlaceholder, 1)

	root := md.Parser().Parse(text.NewReader([]byte(withPlaceholder)))
	headings := assignIDs(root, []byte(withPlaceholder))

	var buf bytes.Buffer
	if err := md.Renderer().Render(&buf, []byte(withPlaceholder), root); err != nil {
		return Rendered{}, err
	}
	out := buf.String()

	toc := []Heading{}
	for _, h := range headings {
		// The table of contents does not list itself.
		if h.Level == 2 && strings.EqualFold(strings.TrimSpace(h.Title), "содержание") {
			continue
		}
		toc = append(toc, h)
	}
	out = strings.Replace(out, "<p>"+tocPlaceholder+"</p>", tocHTML(toc), 1)
	out = rewriteDocLinks(out)

	return Rendered{Slug: d.Slug, Title: d.Title, HTML: out, TOC: toc}, nil
}

// assignIDs gives every heading a stable anchor and returns the headings in
// document order. The id is derived from the heading's text — lower case,
// letters and digits only, runs of everything else collapsed into one dash —
// which is the same rule GitHub uses, so a link written for one target works on
// the other. Duplicates get -1, -2 … appended, as they do there.
func assignIDs(root ast.Node, src []byte) []Heading {
	seen := map[string]int{}
	var out []Heading
	_ = ast.Walk(root, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		h, ok := n.(*ast.Heading)
		if !ok {
			return ast.WalkContinue, nil
		}
		title := strings.TrimSpace(nodeText(h, src))
		id := slugify(title)
		if id == "" {
			id = "section"
		}
		if n, dup := seen[id]; dup {
			seen[id] = n + 1
			id = fmt.Sprintf("%s-%d", id, n)
		} else {
			seen[id] = 1
		}
		h.SetAttributeString("id", []byte(id))
		if h.Level >= 2 {
			out = append(out, Heading{ID: id, Title: title, Level: h.Level})
		}
		return ast.WalkSkipChildren, nil
	})
	return out
}

// nodeText collects the plain text of a node: what a heading reads as once the
// markup is gone.
func nodeText(n ast.Node, src []byte) string {
	var b strings.Builder
	var walk func(ast.Node)
	walk = func(n ast.Node) {
		for c := n.FirstChild(); c != nil; c = c.NextSibling() {
			switch t := c.(type) {
			case *ast.Text:
				b.Write(t.Segment.Value(src))
			case *ast.String:
				b.Write(t.Value)
			default:
				walk(c)
			}
		}
	}
	walk(n)
	return b.String()
}

func slugify(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			dash = false
			b.WriteRune(r)
			continue
		}
		dash = true
	}
	return b.String()
}

// tocHTML renders the table of contents: nested lists for levels 2 and 3.
func tocHTML(headings []Heading) string {
	if len(headings) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(`<nav class="doc-toc" aria-label="Содержание"><ol>`)
	openLi, openSub := false, false // the previous item, and its nested list
	for _, h := range headings {
		switch h.Level {
		case 2:
			if openSub {
				b.WriteString(`</ol>`)
				openSub = false
			}
			if openLi {
				b.WriteString(`</li>`)
			}
			b.WriteString(`<li>` + tocLink(h))
			openLi = true
		case 3:
			if !openLi {
				// A sub-heading before any section heading: no list to nest into.
				b.WriteString(`<li>` + tocLink(h) + `</li>`)
				continue
			}
			if !openSub {
				b.WriteString(`<ol class="doc-toc-sub">`)
				openSub = true
			}
			b.WriteString(`<li>` + tocLink(h) + `</li>`)
		}
	}
	if openSub {
		b.WriteString(`</ol>`)
	}
	if openLi {
		b.WriteString(`</li>`)
	}
	b.WriteString(`</ol></nav>`)
	return b.String()
}

func tocLink(h Heading) string {
	return fmt.Sprintf(`<a href="#%s">%s</a>`,
		html.EscapeString(url.PathEscape(h.ID)), html.EscapeString(h.Title))
}

// rewriteDocLinks turns a link to a sibling markdown file into a link to that
// document's page, so the text reads the same in the repository and in the UI.
func rewriteDocLinks(in string) string {
	load()
	for _, d := range docsList {
		// 02-search.md and 02-search.md#anchor both point at the page.
		pair := strings.NewReplacer(
			`href="`+d.file+`"`, `href="/docs?doc=`+d.Slug+`"`,
			`href="`+d.file+`#`, `href="/docs?doc=`+d.Slug+`#`,
		)
		in = pair.Replace(in)
	}
	return in
}

// anchorRenderer writes headings with a clickable anchor next to the text, the
// part of the page a reader copies when they cite a section.
type anchorRenderer struct{}

func (a *anchorRenderer) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(ast.KindHeading, a.renderHeading)
}

func (a *anchorRenderer) renderHeading(w util.BufWriter, src []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	h := node.(*ast.Heading)
	level := h.Level
	if level < 1 || level > 6 {
		level = 2
	}
	if entering {
		if id, ok := h.AttributeString("id"); ok {
			fmt.Fprintf(w, `<h%d id="%s">`, level, html.EscapeString(string(id.([]byte))))
			return ast.WalkContinue, nil
		}
		fmt.Fprintf(w, `<h%d>`, level)
		return ast.WalkContinue, nil
	}
	if id, ok := h.AttributeString("id"); ok {
		fmt.Fprintf(w, `<a class="doc-anchor" href="#%s" aria-label="Ссылка на раздел">#</a>`,
			html.EscapeString(url.PathEscape(string(id.([]byte)))))
	}
	fmt.Fprintf(w, `</h%d>`+"\n", level)
	return ast.WalkContinue, nil
}
