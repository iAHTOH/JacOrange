package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	selfupdater "github.com/iAHTOH/go-selfupdater"

	"jacorange/app"
)

// Тест: версия сборки приводится к semver, который не роняет апдейтер.
// go-selfupdate разбирает текущую версию через semver.MustParse — «dev» и
// короткий git-хеш уронили бы проверку паникой, поэтому они становятся
// 0.0.0-dev (младше любого релиза).
func TestUpdaterVersion(t *testing.T) {
	cases := map[string]string{
		"2.0.0":                    "2.0.0",
		"v2.0.0":                   "2.0.0",
		"1.4.3-home":               "1.4.3-home",
		"1.4.3-12-gabc1234":        "1.4.3-12-gabc1234",
		"dev":                      "0.0.0-dev",
		"26c92e9":                  "0.0.0-dev",
		"":                         "0.0.0-dev",
		"  v1.2.3  ":               "1.2.3",
		"1.4.3-home (dirty build)": "0.0.0-dev",
		"1.0":                      "1.0", // semver.NewVersion принимает неполные версии
	}
	for in, want := range cases {
		if got := updaterVersion(in); got != want {
			t.Errorf("updaterVersion(%q) = %q, want %q", in, got, want)
		}
	}
}

// Тест: подпись настроек, вшиваемых в апдейтер, меняется только при смене
// prerelease/github_token (остальное читается на лету).
func TestUpdateSignature(t *testing.T) {
	base := app.UpdateSettings{Prerelease: false, GitHubToken: ""}
	if updateSignature(base) != updateSignature(app.UpdateSettings{Enable: true, CheckInterval: "1h", Docker: true, Auto: true}) {
		t.Error("смена enable/check_interval/docker/auto не должна пересобирать апдейтер")
	}
	if updateSignature(base) == updateSignature(app.UpdateSettings{Prerelease: true}) {
		t.Error("prerelease должен менять подпись")
	}
	if updateSignature(base) == updateSignature(app.UpdateSettings{GitHubToken: "ghp_x"}) {
		t.Error("github_token должен менять подпись")
	}
}

// Тест: окно автоустановки — 03:00–05:00 по локальному времени.
func TestInAutoUpdateWindow(t *testing.T) {
	at := func(h, m int) time.Time { return time.Date(2026, 12, 26, h, m, 0, 0, time.Local) }
	cases := []struct {
		t    time.Time
		want bool
	}{
		{at(2, 59), false},
		{at(3, 0), true},
		{at(4, 59), true},
		{at(5, 0), false},
		{at(12, 0), false},
		{at(23, 59), false},
	}
	for _, c := range cases {
		if got := inAutoUpdateWindow(c.t); got != c.want {
			t.Errorf("inAutoUpdateWindow(%s) = %v, want %v", c.t.Format("15:04"), got, c.want)
		}
	}
}

// Тест: решение об автоустановке — только в окне, при включённой настройке,
// наличии пути обновления и версии, на которой ещё не падали.
func TestAutoUpdateWanted(t *testing.T) {
	night := time.Date(2026, 12, 26, 4, 0, 0, 0, time.Local)
	day := time.Date(2026, 12, 26, 14, 0, 0, 0, time.Local)

	if !autoUpdateWanted(true, true, night, "2.0.0", "") {
		t.Error("ночью, при включённой автоустановке и известном релизе — должны обновляться")
	}
	cases := []struct {
		name           string
		on, hasPath    bool
		now            time.Time
		latest, failed string
	}{
		{"выключено", false, true, night, "2.0.0", ""},
		{"нечем обновлять", true, false, night, "2.0.0", ""},
		{"обновления нет", true, true, night, "", ""},
		{"день", true, true, day, "2.0.0", ""},
		{"эта версия уже падала", true, true, night, "2.0.0", "2.0.0"},
	}
	for _, c := range cases {
		if autoUpdateWanted(c.on, c.hasPath, c.now, c.latest, c.failed) {
			t.Errorf("%s: ожидался отказ от обновления", c.name)
		}
	}
	if !autoUpdateWanted(true, true, night, "2.0.1", "2.0.0") {
		t.Error("новая версия после неудачной должна пробоваться снова")
	}
}

// Тест: запись/чтение файла статуса OTA — фаза, владелец и сообщение об
// ошибке (из журнала helper'а, когда своего текста нет).
func TestOTAStatusRoundTrip(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("JACORANGE_DATA_DIR", dir)

	if st := readOTAStatus(); st.Phase != "idle" {
		t.Fatalf("без файла ожидалась фаза idle, получили %q", st.Phase)
	}

	if err := writeOTAStatus("pulling", ""); err != nil {
		t.Fatalf("writeOTAStatus: %v", err)
	}
	st := readOTAStatus()
	if st.Phase != "pulling" || st.Origin != instanceID {
		t.Fatalf("получили %+v, ожидали pulling от %s", st, instanceID)
	}
	if !st.active() {
		t.Error("pulling должен считаться активной фазой")
	}

	// failed без своего сообщения — текст берётся из хвоста журнала helper'а.
	if err := os.WriteFile(filepath.Join(dir, ".ota-helper.log"),
		[]byte("строка 1\ncompose pull failed (rc=1)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeOTAStatus("failed", ""); err != nil {
		t.Fatal(err)
	}
	st = readOTAStatus()
	if st.Phase != "failed" || st.active() {
		t.Fatalf("ожидалась неактивная фаза failed, получили %+v", st)
	}
	if !strings.Contains(st.Message, "compose pull failed") {
		t.Errorf("сообщение об ошибке должно прийти из журнала, получили %q", st.Message)
	}

	// Своё сообщение важнее журнала.
	if err := writeOTAStatus("failed", "диск переполнен"); err != nil {
		t.Fatal(err)
	}
	if st = readOTAStatus(); st.Message != "диск переполнен" {
		t.Errorf("ожидалось своё сообщение, получили %q", st.Message)
	}

	// Неизвестная фаза трактуется как idle (мусор в файле не должен ломать панель).
	if err := writeOTAStatus("wat", ""); err != nil {
		t.Fatal(err)
	}
	if st = readOTAStatus(); st.Phase != "idle" {
		t.Errorf("неизвестная фаза должна читаться как idle, получили %q", st.Phase)
	}
}

// Тест: скрипт helper'а тянет образ, пересоздаёт только свой сервис, пишет
// фазы в файл статуса и экранирует пути.
func TestHelperScript(t *testing.T) {
	env := &dockerEnv{
		Project:       "jacorange",
		Service:       "jacorange",
		ComposeFiles:  []string{"/srv/compose/jacorange/jacorange.yml"},
		WorkingDir:    "/srv/compose/jacorange",
		ConfigHostDir: "/docker/jacorange",
		ContainerID:   "abc123",
		Image:         "ghcr.io/iahtoh/jacorange:latest",
	}
	script := env.helperScript(env.ComposeFiles, "/docker/jacorange/.ota-status", "/docker/jacorange/.ota-helper.log", true)

	for _, want := range []string{
		"docker compose -f '/srv/compose/jacorange/jacorange.yml' pull 'jacorange'",
		"docker compose -f '/srv/compose/jacorange/jacorange.yml' up -d --no-deps 'jacorange'",
		"write_status pulling",
		"write_status prepared",
		"write_status done",
		"COMPOSE_PROGRESS=json",
		"> '/docker/jacorange/.ota-helper.log' 2>&1",
		// Владелец операции — текущий процесс: «done» от чужого запуска
		// означает, что нас уже пересоздали на новом образе.
		shellQuote(instanceID),
	} {
		if !strings.Contains(script, want) {
			t.Errorf("в скрипте helper'а нет %q\n%s", want, script)
		}
	}
	if strings.Contains(script, " --force-recreate") || strings.Contains(script, " up -d --no-deps 'jacorange' --remove-orphans") {
		t.Error("пересоздавать сервис нужно без лишних флагов")
	}

	// Без pull-шага (образ уже локально) — скрипт не тянет образ.
	scriptNoPull := env.helperScript(env.ComposeFiles, "/docker/jacorange/.ota-status", "/docker/jacorange/.ota-helper.log", false)
	if strings.Contains(scriptNoPull, "pull") {
		t.Errorf("без pull-шага скрипт не должен тянуть образ:\n%s", scriptNoPull)
	}

	// Проект из двух файлов (compose.yml + compose.override.yml): метка compose
	// перечисляет их через запятую, но `-f a,b` compose не понимает — каждому
	// файлу свой -f.
	two := env.helperScript([]string{"/srv/c/compose.yml", "/srv/c/compose.override.yml"}, "/tmp/s", "/tmp/l", true)
	want := "docker compose -f '/srv/c/compose.yml' -f '/srv/c/compose.override.yml' up -d --no-deps 'jacorange'"
	if !strings.Contains(two, want) {
		t.Errorf("для двух compose-файлов нужен отдельный -f каждому:\n%s", two)
	}
	if strings.Contains(two, "compose.yml,compose.override.yml") {
		t.Errorf("список через запятую попал в один -f:\n%s", two)
	}

	// Одинарная кавычка в пути не должна ломать shell.
	quoted := env.helperScript([]string{"/tmp/it's.yml"}, "/tmp/s", "/tmp/l", false)
	if !strings.Contains(quoted, `'/tmp/it'\''s.yml'`) {
		t.Errorf("путь с кавычкой экранирован неверно:\n%s", quoted)
	}
}

// Тест: имя образа из реестра распознаётся, локальная сборка — нет.
func TestImageHasRepository(t *testing.T) {
	cases := map[string]bool{
		"ghcr.io/iahtoh/jacorange:latest": true,
		"ghcr.io/iahtoh/jacorange":        true,
		"localhost:5000/jacorange:2.0.0":  true,
		"jacorange:local":                 false,
		"jacorange":                       false,
		"<none>":                          false,
		"":                                false,
	}
	for in, want := range cases {
		if got := imageHasRepository(in); got != want {
			t.Errorf("imageHasRepository(%q) = %v, want %v", in, got, want)
		}
	}
}

// Тест: JSON панели обновлений — режим применения выводится из окружения,
// а поля статуса апдейтера отдаются как есть.
func TestUpdateStatusJSON(t *testing.T) {
	st := selfupdater.Status{
		CurrentVersion:  "1.4.3-home",
		LatestVersion:   "2.0.0",
		UpdateAvailable: true,
		InContainer:     true,
		ReleaseURL:      "https://github.com/iAHTOH/JacOrange/releases/tag/2.0.0",
		Changelog:       "- что-то новое",
	}
	t.Setenv("JACORANGE_DATA_DIR", t.TempDir())

	// Контейнер + Docker OTA.
	m := updateStatusJSON(st, true)
	if m["update_mode"] != "docker" || m["can_self_update"] != true {
		t.Errorf("docker-режим: %+v", m)
	}
	if _, ok := m["ota"]; !ok {
		t.Error("в docker-режиме должна быть фаза ota")
	}

	// Контейнер без Docker OTA: обновлять нечем, только уведомление.
	m = updateStatusJSON(st, false)
	if m["update_mode"] != "container" || m["can_self_update"] != false {
		t.Errorf("контейнер без сокета: %+v", m)
	}

	// Хост с доступным на запись бинарником.
	st.InContainer = false
	st.CanSelfUpdate = true
	m = updateStatusJSON(st, false)
	if m["update_mode"] != "binary" || m["can_self_update"] != true {
		t.Errorf("binary-режим: %+v", m)
	}

	// JSON сериализуется (поля — простые типы, без каналов и указателей).
	if _, err := json.Marshal(m); err != nil {
		t.Errorf("marshal: %v", err)
	}
}

// Тест: /admin/update отдаёт JSON только локальным запросам и не требует сети.
func TestAdminUpdateStatusHandler(t *testing.T) {
	s := &Server{Config: app.DefaultConfig()}

	// Не локальный запрос — 403.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/admin/update", nil)
	req.RemoteAddr = "192.0.2.10:5555"
	s.handleAdminUpdateStatus(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("нелокальный запрос: код %d, ожидался 403", rec.Code)
	}

	// Локальный: апдейтер не создан (initUpdater не вызывался) — всё равно 200
	// с текущей версией и флагом enabled=false.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/admin/update", nil)
	req.RemoteAddr = "127.0.0.1:5555"
	s.handleAdminUpdateStatus(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("локальный запрос: код %d, ожидался 200", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("ответ не JSON: %v", err)
	}
	if body["enabled"] != false {
		t.Errorf("без апдейтера enabled должен быть false, получили %v", body["enabled"])
	}
	if body["current_version"] == "" {
		t.Error("current_version должен быть заполнен всегда")
	}
	// Фоновая проверка по умолчанию выключена — панель обязана это показать,
	// чтобы «проверено» не выглядело как «проверяется само».
	if body["background"] != false {
		t.Errorf("по умолчанию background=false, получили %v", body["background"])
	}

	// Включили в конфиге — флаг это отражает (ручная кнопка работает в обоих
	// случаях, флаг описывает только фон).
	cfg := app.DefaultConfig()
	cfg.Update.Enable = true
	s = &Server{Config: cfg}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/admin/update", nil)
	req.RemoteAddr = "127.0.0.1:5555"
	s.handleAdminUpdateStatus(rec, req)
	body = map[string]any{}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("ответ не JSON: %v", err)
	}
	if body["background"] != true {
		t.Errorf("при update.enable=true background должен быть true, получили %v", body["background"])
	}
}

// Тест: apply без обновления отвечает 409 no_update и ничего не запускает.
func TestAdminUpdateApplyHandler(t *testing.T) {
	s := &Server{Config: app.DefaultConfig()}

	// Только POST.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/admin/update/apply", nil)
	req.RemoteAddr = "127.0.0.1:5555"
	s.handleAdminUpdateApply(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET: код %d, ожидался 405", rec.Code)
	}

	// Не локальный — 403 (важно: эндпоинт меняет бинарник/контейнер).
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/admin/update/apply", nil)
	req.RemoteAddr = "192.0.2.10:5555"
	s.handleAdminUpdateApply(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("нелокальный apply: код %d, ожидался 403", rec.Code)
	}

	// Апдейтер не создан — 409 updates_disabled.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/admin/update/apply", nil)
	req.RemoteAddr = "127.0.0.1:5555"
	s.handleAdminUpdateApply(rec, req)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "updates_disabled") {
		t.Fatalf("apply без апдейтера: код %d, тело %s", rec.Code, rec.Body.String())
	}
}

// Тест: check без апдейтера — 409, а не паника.
func TestAdminUpdateCheckHandler(t *testing.T) {
	s := &Server{Config: app.DefaultConfig()}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/admin/update/check", nil)
	req.RemoteAddr = "127.0.0.1:5555"
	s.handleAdminUpdateCheck(rec, req)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "updates_disabled") {
		t.Fatalf("check без апдейтера: код %d, тело %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/admin/update/check", nil)
	req.RemoteAddr = "127.0.0.1:5555"
	s.handleAdminUpdateCheck(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET check: код %d, ожидался 405", rec.Code)
	}
}

// Тест: плановая проверка идёт не чаще интервала, а ручная отметка сдвигает
// расписание (после проверки кнопкой фоновая не дёргает API повторно).
func TestCheckDue(t *testing.T) {
	s := &Server{}
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.Local)

	if !s.checkDue(now, 6*time.Hour) {
		t.Fatal("первая проверка должна быть нужна сразу")
	}
	s.markChecked(now)
	if s.checkDue(now.Add(5*time.Hour), 6*time.Hour) {
		t.Error("через 5 часов при интервале 6ч проверка не нужна")
	}
	if !s.checkDue(now.Add(6*time.Hour), 6*time.Hour) {
		t.Error("через 6 часов проверка нужна")
	}
}

// Тест: неудачная версия запоминается, чтобы автоустановка её не повторяла.
func TestAutoUpdateFailedMemory(t *testing.T) {
	s := &Server{}
	if got := s.autoUpdateFailed(); got != "" {
		t.Fatalf("изначально ожидалась пустая строка, получили %q", got)
	}
	s.markAutoUpdateFailed("2.0.0")
	if got := s.autoUpdateFailed(); got != "2.0.0" {
		t.Errorf("ожидалась 2.0.0, получили %q", got)
	}
}

// Тест: коды ошибок применения читаются панелью однозначно.
func TestUpdateErrorCode(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{selfupdater.ErrInContainer, "in_container"},
		{selfupdater.ErrNotWritable, "not_writable"},
		{selfupdater.ErrNoUpdate, "no_update"},
		{selfupdater.ErrUpdateInProgress, "busy"},
		{ErrDockerRunning, "busy"},
		{ErrLocalImage, "local_image"},
		{ErrDockerUnavailable, "no_docker"},
		{os.ErrPermission, "failed"},
	}
	for _, c := range cases {
		if got := updateErrorCode(c.err); got != c.want {
			t.Errorf("updateErrorCode(%v) = %q, want %q", c.err, got, c.want)
		}
	}
}

// Тест: /admin/update/check отвечает тем же набором полей, что и /admin/update.
// Панель после нажатия «Проверить» показывает ответ как есть, и пропажа
// update_mode/background превращала бы «Установить» в заблокированную кнопку
// без причины.
func TestUpdateStatusResponseShape(t *testing.T) {
	s := &Server{Config: app.DefaultConfig()}
	resp := s.updateStatusResponse(selfupdater.Status{
		CurrentVersion:  "1.0.0",
		LatestVersion:   "2.0.0",
		UpdateAvailable: true,
	})
	for _, k := range []string{
		"current_version", "latest_version", "update_available",
		"update_mode", "enabled", "background", "auto_update",
	} {
		if _, ok := resp[k]; !ok {
			t.Errorf("в ответе нет поля %q", k)
		}
	}
	if resp["enabled"] != false {
		t.Errorf("без апдейтера enabled=false, получили %v", resp["enabled"])
	}
	if resp["background"] != false || resp["auto_update"] != false {
		t.Errorf("по умолчанию фон и автообновление выключены: %v / %v", resp["background"], resp["auto_update"])
	}
	// Без Docker OTA и без права на подмену бинарника режим пустой — панель
	// покажет кнопку «Установить» заблокированной.
	if resp["update_mode"] != "" {
		t.Errorf("update_mode=%v, ожидалась пустая строка", resp["update_mode"])
	}
}
