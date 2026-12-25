package server

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"net/http"
	"strings"

	"jacorange/doc"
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
		writeDocsJSON(w, r, http.StatusMethodNotAllowed, map[string]any{"error": "GET only"})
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
	writeDocsJSON(w, r, http.StatusOK, map[string]any{"docs": docs})
}

// handleDocsDoc returns one document: the rendered HTML, the headings it can
// be jumped to, and the anchors those headings answer to.
func (s *Server) handleDocsDoc(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeDocsJSON(w, r, http.StatusMethodNotAllowed, map[string]any{"error": "GET only"})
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
		writeDocsJSON(w, r, http.StatusNotFound, map[string]any{"error": "no such document"})
		return
	}
	writeDocsJSON(w, r, http.StatusOK, rendered)
}

// writeDocsJSON answers with plain JSON: a document is tens of kilobytes of
// markup, and the canonical encoder the API uses elsewhere escapes every `<`
// as \u003c, which would grow the payload by a fifth for no benefit. The docs
// endpoint is not part of any checksummed exchange, so it does not need the
// canonical form.
//
// A document is mostly text, so it is gzipped when the client asks: 65 КБ of
// markup travel as 12 КБ. The response is built in memory to make that
// possible — no other endpoint in the server needs it.
func writeDocsJSON(w http.ResponseWriter, r *http.Request, status int, v any) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)

	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Vary", "Accept-Encoding")
	h.Set("Cache-Control", "public, max-age=300")

	body := buf.Bytes()
	if len(body) > 1024 && acceptsGzip(r) {
		h.Set("Content-Encoding", "gzip")
		w.WriteHeader(status)
		zw := gzip.NewWriter(w)
		_, _ = zw.Write(body)
		_ = zw.Close()
		return
	}
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// acceptsGzip reports whether the client said it can take a gzip body. The
// header is a list of codings with q-values (`gzip;q=0` means "no"), so the
// only correct question is whether gzip survived the parsing — a plain
// substring search would read q=0 as consent.
func acceptsGzip(r *http.Request) bool {
	if r == nil {
		return false
	}
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		coding, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if !strings.EqualFold(strings.TrimSpace(coding), "gzip") {
			continue
		}
		if q, ok := strings.CutPrefix(strings.TrimSpace(params), "q="); ok && strings.TrimSpace(q) == "0" {
			return false
		}
		return true
	}
	return false
}
