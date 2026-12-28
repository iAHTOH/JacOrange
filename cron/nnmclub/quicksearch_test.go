package nnmclub

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"jacorange/app"
	"jacorange/core"
	"jacorange/internal/teststore"
)

// A real tracker.php?nm= results page. Its rows share nothing with the portal
// listing the sweep walks: the forum comes from tracker.php?f=, the topic link
// carries the title in <b>, and the magnet is not on the page at all — it is
// built later from the .torrent download.
func TestParseSearchHTMLFromRealPage(t *testing.T) {
	b, err := os.ReadFile("testdata/search_page.html")
	if err != nil {
		t.Skipf("no fixture: %v", err)
	}
	items := parseSearchHTML("https://nnmclub.to", string(b), time.Now().UTC())
	if len(items) == 0 {
		t.Fatal("no rows parsed from a real search page")
	}
	for _, it := range items {
		types, _ := it["types"].([]string)
		if len(types) == 0 {
			t.Errorf("row without types: %v", it["title"])
		}
		if strings.TrimSpace(asString(it["name"])) == "" {
			t.Errorf("row without name: %v", it["title"])
		}
		if strings.TrimSpace(asString(it["url"])) == "" {
			t.Errorf("row without url: %v", it["title"])
		}
		if strings.TrimSpace(asString(it["sizeName"])) == "" {
			t.Errorf("row without size: %v", it["title"])
		}
		if strings.TrimSpace(asString(it["_dl"])) == "" {
			t.Errorf("row without a .torrent id: %v", it["title"])
		}
	}
}

func TestNNMClubSearchCat(t *testing.T) {
	cases := []struct {
		forum, title string
		want         string
	}{
		{"Онгоинги", "Koori no Jouheki [2026, TV, 27 эп.] WebRip 1080p raw", "1"},
		{"Отечественные Мультфильмы 20-го века (HD, FHD, UHD)", "Стрекоза и муравей (1961) HDTVRip", "7"},
		{"Зарубежные сериалы", "Пацаны / The Boys (2019) WEB-DL", "4"},
		{"Новинки кино", "Дюна / Dune (2021) BDRip 1080p", "6"},
		{"", "Пацаны [S03] (2022) WEB-DL 1080p", "4"},
	}
	for _, c := range cases {
		if got := nnmclubSearchCat(c.forum, c.title); got != c.want {
			t.Errorf("nnmclubSearchCat(%q, %q) = %s, want %s", c.forum, c.title, got, c.want)
		}
	}
}

func TestQuickSearchCancellationStopsPageRequest(t *testing.T) {
	core.SetSessionStoreDir(t.TempDir())
	started := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)

	cfg := app.DefaultConfig()
	cfg.NNMClub.Host = srv.URL
	cfg.FlareSolverr.Enable = false
	p := New(cfg, teststore.New(cfg, t.TempDir()), t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := p.QuickSearch(ctx, "Ход королевы")
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("поиск не запросил страницу трекера")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("ожидалась отмена поиска, получено: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("загрузка поисковой страницы игнорирует отмену live-поиска")
	}
}

func TestDecodeNNMHTMLHandlesBothEncodings(t *testing.T) {
	if got := decodeNNMHTML([]byte("Ход королевы")); got != "Ход королевы" {
		t.Errorf("UTF-8 decoded as %q", got)
	}
	cp1251 := []byte{0xd5, 0xee, 0xe4, 0x20, 0xea, 0xee, 0xf0, 0xee, 0xeb, 0xe5, 0xe2, 0xfb}
	if got := decodeNNMHTML(cp1251); got != "Ход королевы" {
		t.Errorf("CP1251 decoded as %q", got)
	}
}

func TestQuickSearchDecodesRenderedUTF8WithoutMojibake(t *testing.T) {
	core.SetSessionStoreDir(t.TempDir())
	const page = `<html><head><title>NNM-Club</title></head><body><table>
<tr class="prow1">
  <td><a class="gen" href="tracker.php?f=4">Зарубежные сериалы</a></td>
  <td class="genmed"><a class="genmed topictitle" href="viewtopic.php?t=123"><b>Ход королевы / The Queen's Gambit (2020) WEBRip [H.264/1080p] (сезон 1, серии 1-7 из 7)</b></a></td>
  <td><a href="download.php?id=456">[DL]</a></td>
  <td class="gensmall"><u>123456</u> 5.31 GB</td>
  <td class="seedmed"><b>10</b></td><td class="leechmed"><b>2</b></td>
  <td class="gensmall"><u>1798450000</u> 15-12-2026<br>12:00</td>
</tr></table></body></html>`
	const announce = "https://nnmclub.to/forum/bt/announce.php"
	torrent := []byte("d8:announce" + strconv.Itoa(len(announce)) + ":" + announce +
		"13:announce-listll" + strconv.Itoa(len(announce)) + ":" + announce + "ee" +
		"4:infod6:lengthi1024e4:name4:Test12:piece lengthi16384eee")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/forum/download.php") {
			_, _ = w.Write(torrent)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(page))
	}))
	defer srv.Close()
	cfg := app.DefaultConfig()
	cfg.NNMClub.Host = srv.URL
	cfg.FlareSolverr.Enable = false
	db := teststore.New(cfg, t.TempDir())
	p := New(cfg, db, t.TempDir())
	added, err := p.QuickSearch(context.Background(), "Ход королевы")
	if err != nil {
		t.Fatalf("QuickSearch: %v", err)
	}
	if added != 1 {
		t.Fatalf("added = %d, want 1", added)
	}
	bucket, err := db.OpenReadOrEmpty(db.KeyDb("Ход королевы", ""))
	if err != nil {
		t.Fatal(err)
	}
	if len(bucket) != 1 {
		t.Fatalf("правильная корзина пуста: нет записи с нормальной кириллицей")
	}
	for _, row := range bucket {
		if row["name"] != "Ход королевы" {
			t.Errorf("name = %q, want Ход королевы", row["name"])
		}
		if types, _ := row["types"].([]string); len(types) != 1 || types[0] != "serial" {
			t.Errorf("types = %#v, want [serial]", row["types"])
		}
	}
}
