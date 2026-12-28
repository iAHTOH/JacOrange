package torrentpier

import (
	"strings"
	"testing"
	"time"
)

const torRowsFixture = `
<table>
<tr id="tor_101" class="hl-tr">
  <td>1</td>
  <td><a href="./viewtopic.php?t=101" class="tLink">Убить Кастро / Killing Castro (2026) WEB-DL 1080p</a>
      <a class="gen" href="tracker.php?f=3">Зарубежные кинофильмы</a>
      <a href="magnet:?xt=urn:btih:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa&amp;dn=Killing+Castro">magnet</a></td>
  <td>2</td><td>3</td><td>4</td>
  <td><u>4.5 GB</u></td>
  <td class="seedmed"><b>12</b></td>
  <td class="leechmed"><b>3</b></td>
  <td>8</td>
  <td><u>1798450000</u></td>
</tr>
<tr id="tor_102">
  <td>1</td>
  <td><a href="./viewtopic.php?t=102">Сериал / Some Show / Сезон 1 (2026) WEBRip</a>
      <a class="gen" href="tracker.php?f=410">Зарубежные сериалы</a></td>
  <td>2</td><td>3</td><td>4</td>
  <td><u>1.2 GB</u></td>
  <td class="seedmed"><b>5</b></td>
  <td class="leechmed"><b>1</b></td>
  <td>2</td>
  <td><u>1798450100</u></td>
</tr>
</table>`

func testTypes(cat string) []string {
	switch cat {
	case "3", "5":
		return []string{"movie"}
	case "410":
		return []string{"serial"}
	default:
		return nil
	}
}

const uzNewMarkupFixture = `
<table>
<tr class="tCenter hl-tr" id="tor_75727">
  <td class="row1"><img src="/assets/images/theme/icon_minipost_new.gif" class="icon1" alt="Новое" /></td>
  <td class="row1 tCenter" title="проверено"><span class="tor-icon tor-approved">&radic;</span></td>
  <td class="row1"><a class="gen" href="/forums/fil-my-hdvideo.5">Фильмы (HDvideo)</a></td>
  <td class="row4 med tLeft">
    <a class="genmed tLink" href="/threads/film-new.75727"><b>Фильм / Film (Режиссёр) [2026, WEB-DL 1080p]</b></a>
  </td>
  <td class="row1"><span class="colorSuperMod">Uploader</span></td>
  <td class="row4 small nowrap">
    <u>11249444283</u>
    <a class="small tr-dl" title="Скачать" href="/dl/75727">10.5&nbsp;GB</a>
    <a title="Magnet-ссылка" href="magnet:?xt=urn:btih:cccccccccccccccccccccccccccccccccccccccc&amp;dn=Film">m</a>
  </td>
  <td class="row4 seedmed" title="Сидов"><b>226</b></td>
  <td class="row4 leechmed" title="Личеров"><b>271</b></td>
  <td class="row4 small" style="padding: 3px 4px 2px;"><p><span>0</span><span> | </span><span>12</span></p></td>
  <td class="row4 small nowrap" title="Добавлен">
    <u>1798443444</u>
    <p>Сегодня, в 12:37</p>
    <p>28-дек-26</p>
  </td>
</tr>
<tr class="tCenter hl-tr" id="tor_75728">
  <td class="row1"><a class="gen" href="/forums/arkady.115">Аркады</a></td>
  <td class="row4 med tLeft">
    <a class="genmed tLink" href="/threads/game.75728"><b>Game (2026) PC</b></a>
  </td>
  <td class="row4 small nowrap">
    <u>1000</u><a class="small tr-dl" href="/dl/75728">1 MB</a>
    <a href="magnet:?xt=urn:btih:dddddddddddddddddddddddddddddddddddddddd">m</a>
  </td>
  <td class="row4 seedmed"><b>1</b></td>
  <td class="row4 leechmed"><b>0</b></td>
  <td class="row4 small"></td>
  <td class="row4 small nowrap"><u>1798443444</u></td>
</tr>
</table>`

func TestParseRowsUzTrackerNewMarkup(t *testing.T) {
	items := parseRows(uzNewMarkupFixture, "https://uztracker.me", testTypes)
	if len(items) != 1 {
		t.Fatalf("got %d rows, want 1 video row (game category must be skipped)", len(items))
	}
	first := items[0]
	if first["title"] != "Фильм / Film (Режиссёр) [2026, WEB-DL 1080p]" {
		t.Errorf("title = %q", first["title"])
	}
	if first["name"] != "Фильм" || first["originalname"] != "Film" || asInt(first["relased"]) != 2026 {
		t.Errorf("parsed names = %q / %q / %v", first["name"], first["originalname"], first["relased"])
	}
	if first["url"] != "https://uztracker.me/threads/film-new.75727" {
		t.Errorf("url = %q", first["url"])
	}
	if first["sizeName"] != "10.5 GB" {
		t.Errorf("sizeName = %q, want %q", first["sizeName"], "10.5 GB")
	}
	if asInt(first["sid"]) != 226 || asInt(first["pir"]) != 271 {
		t.Errorf("sid/pir = %v/%v", first["sid"], first["pir"])
	}
	if !strings.HasPrefix(asString(first["magnet"]), "magnet:?xt=urn:btih:cccc") {
		t.Errorf("magnet = %q", first["magnet"])
	}
	if types, _ := first["types"].([]string); len(types) != 1 || types[0] != "movie" {
		t.Errorf("types = %#v", types)
	}
}

func TestMagnetNeedsTorrentDownload(t *testing.T) {
	cases := []struct {
		magnet string
		want   bool
	}{
		{"magnet:?xt=urn:btih:11488e68e65fb090d7d5a7ee39d85bbc07507e7c&dn=Le+Mans", false},
		// UzTracker отдаёт такой хэш из-за потери невалидного UTF-8.
		{"magnet:?xt=urn:btih:1148efbfbd68efbfbd5fefbfbdefbfbdefbfbdd5&dn=Le+Mans", true},
		{"magnet:?xt=urn:btih:not-a-valid-hash&dn=Le+Mans", true},
		{"", false},
	}
	for _, tc := range cases {
		if got := magnetNeedsTorrentDownload(tc.magnet); got != tc.want {
			t.Errorf("magnetNeedsTorrentDownload(%q) = %v, want %v", tc.magnet, got, tc.want)
		}
	}
}

func TestParseRowsTorrentPier(t *testing.T) {
	items := parseRows(torRowsFixture, "https://example.test", testTypes)
	if len(items) != 2 {
		t.Fatalf("got %d rows, want 2", len(items))
	}
	first := items[0]
	if first["title"] != "Убить Кастро / Killing Castro (2026) WEB-DL 1080p" {
		t.Errorf("title = %q", first["title"])
	}
	if first["name"] != "Убить Кастро" || first["originalname"] != "Killing Castro" || asInt(first["relased"]) != 2026 {
		t.Errorf("parsed names = %q / %q / %v", first["name"], first["originalname"], first["relased"])
	}
	if first["url"] != "https://example.test/viewtopic.php?t=101" {
		t.Errorf("url = %q", first["url"])
	}
	if first["sizeName"] != "4.5 GB" || asInt(first["sid"]) != 12 || asInt(first["pir"]) != 3 {
		t.Errorf("size/sid/pir = %v/%v/%v", first["sizeName"], first["sid"], first["pir"])
	}
	if !strings.HasPrefix(asString(first["magnet"]), "magnet:?xt=urn:btih:aaaa") {
		t.Errorf("magnet = %q", first["magnet"])
	}
	created, err := time.Parse(time.RFC3339Nano, asString(first["createTime"]))
	if err != nil || created.Unix() != 1798450000 {
		t.Errorf("createTime = %q (%v)", first["createTime"], err)
	}
	if types, _ := first["types"].([]string); len(types) != 1 || types[0] != "movie" {
		t.Errorf("types = %#v", first["types"])
	}
	second := items[1]
	if types, _ := second["types"].([]string); len(types) != 1 || types[0] != "serial" {
		t.Errorf("serial types = %#v", second["types"])
	}
}
