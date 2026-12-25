package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"unicode/utf8"

	"jacorange/app"
)

// The opt-in request log must not disturb the response: same status, same
// body. It is a debugging aid for "the client says the parser is silent",
// where the answer is usually a 404 from a path the plugin built differently.
func TestAccessLogPassesTheResponseThrough(t *testing.T) {
	s := &Server{Config: app.Config{LogRequests: true}}
	h := s.middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1.0/torrents?search=x", nil))

	if rec.Code != http.StatusTeapot {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusTeapot)
	}
	if rec.Body.String() != `{"ok":true}` {
		t.Errorf("body = %q", rec.Body.String())
	}

	// A handler that writes no header at all still answers 200 — the wrapper
	// must report that, not a zero.
	w := &accessLogWriter{ResponseWriter: httptest.NewRecorder()}
	if got := w.status(); got != http.StatusOK {
		t.Errorf("status() on an untouched writer = %d, want 200", got)
	}
}

func TestTruncateQuery(t *testing.T) {
	if got := truncateQuery("a=1"); got != "a=1" {
		t.Errorf("short query changed: %q", got)
	}
	long := make([]byte, 400)
	for i := range long {
		long[i] = 'x'
	}
	if got := truncateQuery(string(long)); utf8.RuneCountInString(got) != 301 {
		t.Errorf("long query not truncated: runes=%d", utf8.RuneCountInString(got))
	}
}
