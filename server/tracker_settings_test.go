package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	"jacorange/app"
)

// trackerSettingsHandler — mux с одним новым обработчиком: middleware не нужен,
// isLocalOrAuthed() пускает локальный запрос (httptest без RemoteAddr — это
// loopback), а проверка прав у него своя, как у /admin/config.
func trackerSettingsHandler(s *Server) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/admin/tracker-settings", s.handleAdminTrackerSettings)
	return mux
}

// localReq — запрос с loopback-адресом: isLocalOrAuthed() пускает локального
// администратора без apikey и сессии, как /admin/config.
func localReq(method, target string, body io.Reader) *http.Request {
	r := httptest.NewRequest(method, target, body)
	r.RemoteAddr = "127.0.0.1:41337"
	return r
}

// Страница трекеров читает и сохраняет настройки одного парсера через
// /admin/tracker-settings: только свою секцию, не весь конфиг (в нём пароли
// прокси, ключи p2p и хеш пароля администратора).
func TestAdminTrackerSettingsRoundTrip(t *testing.T) {
	cfg := app.DefaultConfig()
	cfg.Selezen.Host = "use.selezen.club"
	cfg.Selezen.ParseDelay = 700
	cfg.Kinozal.Host = "kinozal.tv"
	cfg.Kinozal.Cookie = "kinozal-cookie"
	cfg.Auth.PasswordHash = "hash-keep"

	s, dir := newAuthServer(t, cfg)
	h := trackerSettingsHandler(s)

	// GET отдаёт ровно секцию этого трекера.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, localReq(http.MethodGet, "/admin/tracker-settings?name=Selezen", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET Selezen: %d %s", rec.Code, rec.Body.String())
	}
	var got struct {
		OK       bool                `json:"ok"`
		Name     string              `json:"name"`
		Settings app.TrackerSettings `json:"settings"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("ответ не разобрался: %v (%s)", err, rec.Body.String())
	}
	if !got.OK || got.Name != "Selezen" || got.Settings.Host != "use.selezen.club" || got.Settings.ParseDelay != 700 {
		t.Fatalf("GET вернул не ту секцию: %s", rec.Body.String())
	}

	// POST сохраняет присланное и ничего больше не трогает.
	body := `{"host":"selezen.example","alias":"","cookie":"","log":true,"useproxy":true,` +
		`"insecureSkipVerify":false,"fetchmode":"flaresolverr","useragent":"UA/1",` +
		`"reqMinute":0,"parseDelay":1200,"login":{"u":"user","p":"pass"}}`
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, localReq(http.MethodPost, "/admin/tracker-settings?name=Selezen", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST Selezen: %d %s", rec.Code, rec.Body.String())
	}

	after := s.GetConfig()
	if after.Selezen.Host != "selezen.example" || after.Selezen.ParseDelay != 1200 ||
		after.Selezen.FetchMode != "flaresolverr" || after.Selezen.Login.U != "user" || !after.Selezen.UseProxy {
		t.Errorf("секция Selezen не сохранилась: %+v", after.Selezen)
	}
	// Соседние секции и пароль администратора — не тронуты.
	if after.Kinozal != cfg.Kinozal {
		t.Errorf("чужая секция изменилась: %+v", after.Kinozal)
	}
	if after.Auth.PasswordHash != "hash-keep" {
		t.Errorf("хеш пароля администратора изменился: %q", after.Auth.PasswordHash)
	}

	// Сохранение ушло в init.yaml, а не только в память: перечитываем файл.
	if _, err := os.Stat(dir + "/init.yaml"); err != nil {
		t.Fatalf("init.yaml не записан: %v", err)
	}
	reloaded, err := app.LoadConfig(dir + "/init.yaml")
	if err != nil {
		t.Fatalf("init.yaml не читается: %v", err)
	}
	if reloaded.Selezen.Host != "selezen.example" || reloaded.Selezen.UserAgent != "UA/1" {
		t.Errorf("в init.yaml не то, что сохранили: %+v", reloaded.Selezen)
	}
	if reloaded.Kinozal.Cookie != "kinozal-cookie" {
		t.Errorf("в init.yaml потерялась чужая секция: %+v", reloaded.Kinozal)
	}
}

// Имя секции приходит из браузера, поэтому оно обязано проверяться: иначе
// этот путь стал бы способом записать что угодно в любое место init.yaml.
func TestAdminTrackerSettingsRejectsUnknownSection(t *testing.T) {
	s, _ := newAuthServer(t, app.DefaultConfig())
	h := trackerSettingsHandler(s)

	for _, name := range []string{"", "Auth", "Postgres", "TrackerSettings", "Zzz", "UnknownTracker"} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, localReq(method, "/admin/tracker-settings?name="+name, strings.NewReader(`{}`)))
			if rec.Code != http.StatusBadRequest {
				t.Errorf("%s name=%q: %d, ждали 400 (%s)", method, name, rec.Code, rec.Body.String())
			}
		}
	}

	// Опечатка в имени поля — ошибка, а не тихая потеря настройки.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, localReq(http.MethodPost, "/admin/tracker-settings?name=Selezen",
		strings.NewReader(`{"parseDelya":1200}`)))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("неизвестное поле: %d, ждали 400 (%s)", rec.Code, rec.Body.String())
	}
}

// У каждого парсера из /stats/parsers есть секция настроек, и наоборот: строка
// трекера на странице — единственное место, где эти настройки теперь правятся,
// поэтому «трекер есть, а настроить его негде» не должно быть возможно.
func TestEveryTrackerRowHasASettingsSection(t *testing.T) {
	var sections []string
	ct := reflect.TypeOf(app.Config{})
	for i := 0; i < ct.NumField(); i++ {
		if ct.Field(i).Type == reflect.TypeOf(app.TrackerSettings{}) {
			sections = append(sections, ct.Field(i).Name)
		}
	}
	if len(sections) < 20 {
		t.Fatalf("нашлось всего %d секций — рефлексия врёт, а не страница", len(sections))
	}

	fromRows := map[string]bool{}
	for _, name := range trackerNames {
		sec := trackerSections[name]
		if sec == "" {
			t.Errorf("у парсера %s нет секции настроек", name)
			continue
		}
		fromRows[sec] = true
	}
	for _, sec := range sections {
		if !fromRows[sec] {
			t.Errorf("секция %s есть в конфиге, но ни одна строка /stats/parsers на неё не указывает", sec)
		}
		delete(fromRows, sec)
	}
	for sec := range fromRows {
		t.Errorf("строка /stats/parsers указывает на несуществующую секцию %s", sec)
	}
}
