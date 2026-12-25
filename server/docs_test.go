package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// docsGet runs one docs handler and decodes the JSON answer.
func docsGet(t *testing.T, h http.HandlerFunc, path string) (int, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	h(rec, req)
	var out map[string]any
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s answered with invalid JSON: %v\n%s", path, err, rec.Body.String())
		}
	}
	return rec.Code, out
}

// The list is what the page shows as a switcher and what it falls back to, so
// it has to name every embedded document with its title.
func TestDocsListNamesTheDocuments(t *testing.T) {
	srv := &Server{}
	code, out := docsGet(t, srv.handleDocsList, "/api/v1.0/docs")
	if code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	docs, _ := out["docs"].([]any)
	if len(docs) == 0 {
		t.Fatal("no documents listed")
	}
	found := false
	for _, d := range docs {
		m, _ := d.(map[string]any)
		if m["slug"] == "database" {
			found = true
			if m["title"] != "База данных" {
				t.Errorf("title = %v", m["title"])
			}
		}
	}
	if !found {
		t.Fatalf("01-database.md is not listed: %v", out)
	}
}

// A document arrives as HTML with its anchors and its table of contents, and
// the two agree — the page only injects what it is given.
func TestDocsDocumentCarriesHTMLAnchorsAndTOC(t *testing.T) {
	srv := &Server{}
	code, out := docsGet(t, srv.handleDocsDoc, "/api/v1.0/docs/database")
	if code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	html, _ := out["html"].(string)
	if !strings.Contains(html, `class="doc-toc"`) {
		t.Error("the rendered document has no table of contents")
	}
	if !strings.Contains(html, `class="doc-anchor"`) {
		t.Error("headings have no anchor links")
	}
	toc, _ := out["toc"].([]any)
	if len(toc) < 10 {
		t.Fatalf("toc has %d entries", len(toc))
	}
	for _, h := range toc {
		m, _ := h.(map[string]any)
		id, _ := m["id"].(string)
		if id == "" {
			t.Fatalf("toc entry without an id: %v", m)
		}
		if !strings.Contains(html, `id="`+id+`"`) {
			t.Errorf("toc points at #%s, which the document does not have", id)
		}
	}
	if out["title"] != "База данных" {
		t.Errorf("title = %v", out["title"])
	}
}

// An unknown slug is a 404 with an error a human can read — the page shows that
// message, it does not blank out.
func TestDocsUnknownSlugIs404(t *testing.T) {
	srv := &Server{}
	code, out := docsGet(t, srv.handleDocsDoc, "/api/v1.0/docs/no-such-doc")
	if code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", code)
	}
	if msg, _ := out["error"].(string); msg == "" {
		t.Errorf("404 body carries no error: %v", out)
	}
}

// `/api/v1.0/docs/` with nothing after the slash is the list, not an unknown
// document: a trailing slash is what a hand-typed URL usually has.
func TestDocsTrailingSlashIsTheList(t *testing.T) {
	srv := &Server{}
	code, out := docsGet(t, srv.handleDocsDoc, "/api/v1.0/docs/")
	if code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	if _, ok := out["docs"]; !ok {
		t.Errorf("answer is not the document list: %v", out)
	}
}

// The list and the document are two endpoints, and the page has to be wired to
// both, or it would open empty whatever the server answers.
func TestDocsPageCallsTheDocsEndpoints(t *testing.T) {
	body := readWWW(t, "docs.html")
	for _, want := range []string{
		`'/api/v1.0/docs'`,          // the list
		`'/api/v1.0/docs/'`,         // one document
		`getJSON('/api/v1.0/docs')`, // ... and it actually fetches the list
		`id="docBody"`,              // where the text goes
		`id="docToc"`,               // where the sidebar contents goes
	} {
		if !strings.Contains(body, want) {
			t.Errorf("docs.html is missing %s", want)
		}
	}
}

// The document is chosen by `?doc=`, never by the path: the page lives at /docs
// one level deep, so its relative asset paths keep resolving.
func TestDocsPageRoutesByQueryParameter(t *testing.T) {
	body := readWWW(t, "docs.html")
	if !strings.Contains(body, `.get('doc')`) {
		t.Error("docs.html does not read the doc query parameter")
	}
	// The switcher and the address bar are kept on the same address shape.
	if !strings.Contains(body, `'/docs?doc='`) {
		t.Error("docs.html does not build /docs?doc=<slug> links")
	}
}

// The navigation entry resolves to the page that is actually embedded — the
// header links are the same on every page, so a missing page would be a 404
// from five places at once.
func TestDocsNavEntryResolves(t *testing.T) {
	js := readWWW(t, "assets/app.js")
	if !strings.Contains(js, "href: '/docs'") {
		t.Error("app.js has no /docs navigation entry")
	}
	srv := &Server{}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/docs", nil)
	srv.handleDocsPage(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/docs answered %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `data-page="docs"`) {
		t.Error("/docs did not serve the documentation page")
	}
}
