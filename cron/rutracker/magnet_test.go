package rutracker

import "testing"

func TestTopicMagnetUnescapesTheHref(t *testing.T) {
	page := `<table class="vtable"><tr><td>` +
		`<a href="magnet:?xt=urn:btih:B06E56112CF9C2C37D2BD3E07DB9EFA94B61C1D0&amp;tr=http%3A%2F%2Fbt4.t-ru.org%2Fann%3Fmagnet" class="med magnet-link">M</a>` +
		`</td></tr></table>`
	got := topicMagnet(page)
	want := "magnet:?xt=urn:btih:B06E56112CF9C2C37D2BD3E07DB9EFA94B61C1D0&tr=http%3A%2F%2Fbt4.t-ru.org%2Fann%3Fmagnet"
	if got != want {
		t.Errorf("topicMagnet = %q, want %q", got, want)
	}
	if topicMagnet(`<a href="magnet:?xt=urn:btih:X&amp;tr=Y" class="magnet-link">`) == "" {
		t.Error("the plain magnet-link class must match too")
	}
	if topicMagnet(`<html><body>no magnets here</body></html>`) != "" {
		t.Error("a page without a magnet must yield an empty string")
	}
}
