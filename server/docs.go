package server

import (
	"encoding/json"
	"net/http"
	"strings"

	"jacred/doc"
)

// The documentation is a set of markdown files embedded in the binary (package
// doc). The page is a shell like every other page here; the text arrives as
// JSON so the anchors, the table of contents and the cross-document links are
// resolved once, on the server, from the same parse of the document.

// handleDocsPage serves the documentation page. The document is chosen by the
// `doc` query parameter, so the page keeps one address (`/docs`) and the
// relative asset paths of the shell keep working from it.
func (s *Server) handleDocsPage(w http.ResponseWriter, r *http.Request) {
	s.serveHTMLFile(w, r, "docs.html")
}

// handleDocsList returns the set of documents: what the page shows as a
// switcher and what it falls back to when no document was named.
func (s *Server) handleDocsList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeDocsJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "GET only"})
		return
	}
	type item struct {
		Slug  string `json:"slug"`
		Title string `json:"title"`
	}
	list := doc.List()
	docs := make([]item, 0, len(list))
	for _, d := range list {
		docs = append(docs, item{Slug: d.Slug, Title: d.Title})
	}
	writeDocsJSON(w, http.StatusOK, map[string]any{"docs": docs})
}

// handleDocsDoc returns one document: the rendered HTML, the headings it can
// be jumped to, and the anchors those headings answer to.
func (s *Server) handleDocsDoc(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeDocsJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "GET only"})
		return
	}
	slug := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1.0/docs/"), "/")
	// `/api/v1.0/docs/` with nothing after it is the list, not a document.
	if slug == "" {
		s.handleDocsList(w, r)
		return
	}
	rendered, err := doc.Render(slug)
	if err != nil {
		writeDocsJSON(w, http.StatusNotFound, map[string]any{"error": "no such document"})
		return
	}
	writeDocsJSON(w, http.StatusOK, rendered)
}

// writeDocsJSON answers with plain JSON: a document is tens of kilobytes of
// markup, and the canonical encoder the API uses elsewhere escapes every `<`
// as \u003c, which would grow the payload by a fifth for no benefit. The docs
// endpoint is not part of any checksummed exchange, so it does not need the
// canonical form.
func writeDocsJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}
