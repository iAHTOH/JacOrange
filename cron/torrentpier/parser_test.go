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
	case "3":
		return []string{"movie"}
	case "410":
		return []string{"serial"}
	default:
		return nil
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
