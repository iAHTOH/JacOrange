package server

// Самообновление (OTA) из GitHub Releases.
//
// Проверку делает библиотека github.com/iAHTOH/go-selfupdater: спрашивает
// релизы iAHTOH/JacOrange, сравнивает тег с версией, вшитой в бинарник
// (server.Version через -ldflags), и отдаёт статус для панели настроек.
// Скачанный бинарник сверяется с checksums.txt того же релиза.
//
// Применение идёт по одному из двух путей, и выбирает его окружение:
//   - в контейнере с /var/run/docker.sock — Docker OTA (update_docker.go):
//     helper-контейнер тянет новый образ и пересоздаёт compose-сервис;
//   - на хосте — go-selfupdate заменяет исполняемый файл, процесс
//     перезапускается через exec(2) (PID не меняется, systemd не замечает).
//
// Настройки (app.UpdateSettings) читаются на каждом тике цикла, поэтому
// включение/выключение и интервал проверки применяются без перезапуска;
// prerelease и github_token вшиваются в апдейтер при создании и
// пересобираются в UpdateConfig при их изменении.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	selfupdater "github.com/iAHTOH/go-selfupdater"

	"jacorange/app"
	"jacorange/core"
)

// Окно автоустановки (часы локального времени контейнера): ночь, минимум
// читателей.
const (
	autoUpdateWindowStart = 3
	autoUpdateWindowEnd   = 5

	// autoUpdatePollInterval — как часто просыпается цикл обновления. Сам по
	// себе он в сеть не ходит: проверка — раз в CheckInterval, автоустановка —
	// только внутри ночного окна.
	autoUpdatePollInterval = time.Minute
	// autoUpdateRecheckInterval — минимальный интервал между проверками релиза
	// внутри окна автоустановки.
	autoUpdateRecheckInterval = time.Hour
)

// instanceID — идентификатор текущего процесса. Файл статуса OTA пишет helper
// (другой процесс) и наш же процесс до пересоздания контейнера, поэтому фаза
// помечается владельцем: «done» от прошлого запуска означает, что нас уже
// пересоздали на новом образе, а не что операция только что завершилась.
var instanceID = newInstanceID()

// newInstanceID возвращает случайный идентификатор процесса (16 hex).
func newInstanceID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "0"
	}
	return hex.EncodeToString(b[:])
}

// flushRuntimeState сбрасывает на диск то, что держится в памяти процесса:
// сессии трекеров (cf_clearance, авторизация), список автоопределённых
// CF-доменов и буфер журнала парсеров. Вызывается перед подменой бинарника,
// чтобы новый процесс не начинал с потерянных сессий.
func flushRuntimeState() {
	core.FlushSessionStore()
	core.FlushCFAuto()
	core.FlushParserLogs()
}

// updaterVersion приводит версию сборки к виду, который примет апдейтер:
// go-selfupdate разбирает текущую версию как semver (semver.MustParse), и
// «dev» или короткий git-хеш уронили бы проверку паникой. Такие сборки
// считаются младше любого релиза (0.0.0-dev) — локальная сборка и должна
// предлагать обновиться до последнего релиза.
func updaterVersion(v string) string {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if _, err := semver.NewVersion(v); err == nil {
		return v
	}
	return "0.0.0-dev"
}

// updateSignature — по каким полям апдейтер собирается заново: остальные
// настройки читаются на лету из конфига.
func updateSignature(u app.UpdateSettings) string {
	token := ""
	if u.GitHubToken != "" {
		token = "1"
	}
	return boolBit(u.Prerelease) + token
}

func boolBit(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// initUpdater создаёт апдейтер. Ошибка инициализации (например, не удалось
// определить путь к исполняемому файлу) не фатальна: сервер поднимется без
// самообновления, а панель сообщит, что раздел недоступен.
func (s *Server) initUpdater() {
	s.syncUpdater(s.GetConfig().Update)
}

// syncUpdater пересобирает апдейтер, если изменились вшиваемые в него
// настройки. Уже полученный статус (найденный релиз, changelog) переносится,
// чтобы правка галочки не стирала панель до следующей проверки.
func (s *Server) syncUpdater(u app.UpdateSettings) {
	sig := updateSignature(u)
	s.updMu.RLock()
	same := s.updater != nil && s.updSig == sig
	old := s.updater
	s.updMu.RUnlock()
	if same {
		return
	}
	upd, err := selfupdater.New(selfupdater.Config{
		CurrentVersion: updaterVersion(Version),
		RepoOwner:      app.UpdateRepoOwner,
		RepoName:       app.UpdateRepoName,
		// Ассеты релиза — jacorange-<os>-<arch> без архива (build_all.sh с
		// SKIP_ARCHIVE=1); префикс отсекает всё остальное в том же релизе.
		AssetPrefix:     "jacorange",
		AllowPreRelease: u.Prerelease,
		GitHubToken:     u.GitHubToken,
		HTTPClient:      &http.Client{Timeout: 2 * time.Minute},
		Hooks: selfupdater.Hooks{
			OnUpdateAvailable: func(st selfupdater.Status) {
				log.Printf("update: доступна версия %s (сейчас %s)", st.LatestVersion, st.CurrentVersion)
			},
			// Перед подменой бинарника: сохраняем состояние на диск, чтобы
			// новый процесс не начинал с потерянных сессий и кэшей.
			BeforeRestart: s.beforeRestart,
		},
	})
	if err != nil {
		log.Printf("update: самообновление недоступно: %v", err)
		s.updMu.Lock()
		s.updater = nil
		s.updSig = ""
		s.updMu.Unlock()
		return
	}
	s.updMu.Lock()
	s.updater = upd
	s.updSig = sig
	if old != nil {
		s.updTransferred = old.Status()
	}
	s.updMu.Unlock()
}

// beforeRestart вызывается go-selfupdater'ом после подмены бинарника и до
// exec(2). Сбрасываем на диск то, что живёт только в памяти: сессии трекеров
// (cf_clearance, авторизация) и список автоопределённых CF-доменов.
func (s *Server) beforeRestart() error {
	log.Printf("update: подготовка к перезапуску процесса")
	flushRuntimeState()
	return nil
}

// getUpdater возвращает текущий апдейтер (nil — самообновление недоступно).
func (s *Server) getUpdater() *selfupdater.Updater {
	s.updMu.RLock()
	defer s.updMu.RUnlock()
	return s.updater
}

// updaterStatus — статус апдейтера с переносом кэша после пересборки.
// Без апдейтера возвращается пустой статус с одной текущей версией.
func (s *Server) updaterStatus() selfupdater.Status {
	upd := s.getUpdater()
	if upd == nil {
		return selfupdater.Status{CurrentVersion: updaterVersion(Version)}
	}
	st := upd.Status()
	s.updMu.Lock()
	if moved := s.updTransferred; moved.LatestVersion != "" && st.LatestVersion == "" {
		st.LatestVersion = moved.LatestVersion
		st.UpdateAvailable = moved.UpdateAvailable
		st.ReleaseURL = moved.ReleaseURL
		st.ReleaseNotes = moved.ReleaseNotes
		st.Changelog = moved.Changelog
		st.RecentReleases = moved.RecentReleases
		st.LastCheckedAt = moved.LastCheckedAt
		st.LastError = moved.LastError
	}
	s.updTransferred = selfupdater.Status{}
	s.updMu.Unlock()
	return st
}

// RunUpdateLoop ведёт фоновую проверку релизов и автообновление до отмены ctx.
// Настройки читаются на каждом тике, так что правка init.yaml или формы
// настроек применяется без перезапуска процесса.
func (s *Server) RunUpdateLoop(ctx context.Context) {
	ticker := time.NewTicker(autoUpdatePollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			s.updateTick(ctx, now)
		}
	}
}

// updateTick — один шаг цикла: плановая проверка релиза, затем (в ночном окне)
// попытка автоустановки. Момент времени передан параметром, чтобы окно и
// расписание проверялись тестом.
func (s *Server) updateTick(ctx context.Context, now time.Time) {
	upd := s.getUpdater()
	if upd == nil {
		return
	}
	cfg := s.GetConfig().Update
	if cfg.Enable && s.checkDue(now, cfg.Interval()) {
		s.markChecked(now)
		checkCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		st, err := upd.CheckNow(checkCtx)
		cancel()
		if err != nil && !errors.Is(err, selfupdater.ErrUpdateInProgress) {
			log.Printf("update: проверка релиза: %v", err)
		}
		if st.UpdateAvailable {
			log.Printf("update: найдена версия %s (сейчас %s)", st.LatestVersion, st.CurrentVersion)
		}
	}
	s.autoUpdateStep(ctx, now)
}

// checkDue сообщает, пора ли идти в GitHub за релизом: с момента прошлой
// проверки прошёл интервал. Журнал проверок живёт в памяти процесса — при
// рестарте считаем, что проверка нужна, это один запрос к API.
func (s *Server) checkDue(now time.Time, every time.Duration) bool {
	s.updMu.RLock()
	last := s.updCheckedAt
	s.updMu.RUnlock()
	return last.IsZero() || now.Sub(last) >= every
}

// markChecked запоминает момент плановой проверки.
func (s *Server) markChecked(now time.Time) {
	s.updMu.Lock()
	s.updCheckedAt = now
	s.updMu.Unlock()
}

// inAutoUpdateWindow сообщает, попадает ли момент времени в ночное окно
// автоустановки.
func inAutoUpdateWindow(t time.Time) bool {
	h := t.Hour()
	return h >= autoUpdateWindowStart && h < autoUpdateWindowEnd
}

// autoUpdateWanted решает, нужно ли применять обновление прямо сейчас.
// Логика собрана в одной чистой функции: её проверяет тест, а
// autoUpdateStep лишь спрашивает ответ перед запуском обновления.
//   - on — включено ли автообновление в настройках;
//   - hasPath — есть ли чем обновлять (Docker OTA или подмена бинарника);
//   - now — текущий момент (окно 03:00–05:00);
//   - latest — версия последнего релиза (пустая, если обновления нет);
//   - failed — версия, на которой автообновление уже падало.
func autoUpdateWanted(on, hasPath bool, now time.Time, latest, failed string) bool {
	if !on || !hasPath || latest == "" {
		return false
	}
	if !inAutoUpdateWindow(now) {
		return false
	}
	// Версию, на которой попытка уже не удалась, не повторяем: иначе
	// каждую ночь запускалась бы одна и та же неудачная попытка.
	return failed != latest
}

// autoUpdateMode — как приложение умеет обновляться в текущем окружении:
// "docker" (контейнер + сокет), "binary" (хост, файл доступен на запись) или
// "" (нечем).
func (s *Server) autoUpdateMode(st selfupdater.Status) string {
	if s.dockerOTAEnabled() {
		return "docker"
	}
	if st.CanSelfUpdate {
		return "binary"
	}
	return ""
}

// autoUpdateStep — попытка автоустановки на заданный момент времени.
func (s *Server) autoUpdateStep(ctx context.Context, now time.Time) {
	cfg := s.GetConfig().Update
	// auto без enable смысла не имеет: без фоновой проверки о релизе не узнать.
	if !cfg.Enable || !cfg.Auto {
		return
	}
	upd := s.getUpdater()
	if upd == nil {
		return
	}
	if !inAutoUpdateWindow(now) {
		return
	}
	st := s.updaterStatus()
	mode := s.autoUpdateMode(st)
	if mode == "" {
		// Обновлять нечем: контейнер без docker-сокета (или бинарник защищён
		// от записи). Молча ждём, пока администратор обновит вручную.
		return
	}
	if !st.UpdateAvailable || st.LatestVersion == "" {
		// Нужной версии в кэше нет: спрашиваем GitHub, но не чаще раза в час.
		if st.LastCheckedAt.IsZero() || now.Sub(st.LastCheckedAt) > autoUpdateRecheckInterval {
			checkCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
			checked, err := upd.CheckNow(checkCtx)
			cancel()
			if err != nil {
				log.Printf("автообновление: проверка релиза: %v", err)
				return
			}
			st = checked
		}
	}
	if !autoUpdateWanted(true, mode != "", now, st.LatestVersion, s.autoUpdateFailed()) {
		return
	}
	if !st.UpdateAvailable {
		return
	}
	log.Printf("автообновление: применяем %s (режим %s)", st.LatestVersion, mode)
	if mode == "docker" {
		if _, err := s.startDockerOTA(ctx, true); err != nil {
			if errors.Is(err, ErrDockerRunning) {
				return // идёт ручная операция обновления
			}
			log.Printf("автообновление: Docker OTA: %v", err)
			s.markAutoUpdateFailed(st.LatestVersion)
			return
		}
		return
	}
	if err := upd.Apply(ctx); err != nil {
		log.Printf("автообновление: применение: %v", err)
		s.markAutoUpdateFailed(st.LatestVersion)
	}
}

// autoUpdateFailed возвращает версию, на которой автообновление уже не
// сработало (пустая строка — неудач не было).
func (s *Server) autoUpdateFailed() string {
	s.updMu.RLock()
	defer s.updMu.RUnlock()
	return s.updFailed
}

// markAutoUpdateFailed запоминает версию, на которой попытка не удалась,
// чтобы не повторять её каждую ночь.
func (s *Server) markAutoUpdateFailed(version string) {
	s.updMu.Lock()
	s.updFailed = version
	s.updMu.Unlock()
}

// updateErrorCode переводит ошибку применения в машинный код для UI.
func updateErrorCode(err error) string {
	switch {
	case errors.Is(err, selfupdater.ErrInContainer):
		return "in_container"
	case errors.Is(err, selfupdater.ErrNotWritable):
		return "not_writable"
	case errors.Is(err, selfupdater.ErrNoUpdate):
		return "no_update"
	case errors.Is(err, selfupdater.ErrUpdateInProgress):
		return "busy"
	case errors.Is(err, ErrDockerRunning):
		return "busy"
	case errors.Is(err, ErrLocalImage):
		return "local_image"
	case errors.Is(err, ErrDockerUnavailable):
		return "no_docker"
	default:
		return "failed"
	}
}

// updateStatusResponse — тело ответа обоих хендлеров (/admin/update и
// /admin/update/check): статус апдейтера, режим применения, фаза Docker OTA
// и флаги настроек, по которым панель решает, что показывать.
func (s *Server) updateStatusResponse(st selfupdater.Status) map[string]any {
	resp := updateStatusJSON(st, s.dockerOTAEnabled())
	resp["enabled"] = s.getUpdater() != nil // апдейтер создан, а не «есть обновление»
	// background — идёт ли фоновая проверка релизов; выключена по умолчанию,
	// ручная кнопка «Проверить» работает независимо от неё.
	resp["background"] = s.GetConfig().Update.Enable
	resp["auto_update"] = s.GetConfig().Update.Auto
	return resp
}

// handleAdminUpdateStatus — GET /admin/update: состояние апдейтера, режим
// применения и текущая фаза Docker OTA.
func (s *Server) handleAdminUpdateStatus(w http.ResponseWriter, r *http.Request) {
	if !s.isLocalOrAuthed(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{"badip": true})
		return
	}
	st := s.updaterStatus()
	writeJSON(w, http.StatusOK, s.updateStatusResponse(st))
}

// handleAdminUpdateCheck — POST /admin/update/check: принудительная проверка
// релиза. Тело ответа — тот же статус, что отдаёт GET, поэтому панели не
// приходится склеивать два разных формата; ошибки — 409 (идёт другая
// операция) или 502 (не достучались до GitHub) с полем error.
func (s *Server) handleAdminUpdateCheck(w http.ResponseWriter, r *http.Request) {
	if !s.isLocalOrAuthed(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{"badip": true})
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST only"})
		return
	}
	upd := s.getUpdater()
	if upd == nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "updates_disabled"})
		return
	}
	// После ручной проверки плановая считается свежей: не дёргаем API дважды.
	s.markChecked(time.Now())
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	st, err := upd.CheckNow(ctx)
	if err != nil {
		code := http.StatusBadGateway
		if errors.Is(err, selfupdater.ErrUpdateInProgress) {
			code = http.StatusConflict
		}
		resp := s.updateStatusResponse(st)
		resp["error"] = err.Error()
		writeJSON(w, code, resp)
		return
	}
	if st.UpdateAvailable {
		log.Printf("update: проверено вручную, доступна версия %s", st.LatestVersion)
	}
	writeJSON(w, http.StatusOK, s.updateStatusResponse(st))
}

// handleAdminUpdateApply — POST /admin/update/apply: скачать и применить
// обновление. В контейнере с Docker OTA — пересоздание контейнера через
// helper; иначе — подмена бинарника библиотекой.
func (s *Server) handleAdminUpdateApply(w http.ResponseWriter, r *http.Request) {
	if !s.isLocalOrAuthed(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{"badip": true})
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST only"})
		return
	}
	if s.dockerOTAEnabled() {
		if _, err := s.startDockerOTA(r.Context(), true); err != nil {
			code := http.StatusInternalServerError
			switch {
			case errors.Is(err, ErrDockerRunning):
				code = http.StatusConflict
			case errors.Is(err, ErrLocalImage), errors.Is(err, ErrDockerUnavailable):
				code = http.StatusBadRequest
			}
			writeJSON(w, code, map[string]string{"error": updateErrorCode(err), "detail": err.Error()})
			return
		}
		st := s.updaterStatus()
		log.Printf("update: запущен Docker OTA до версии %s", st.LatestVersion)
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "restarting", "mode": "docker"})
		return
	}
	upd := s.getUpdater()
	if upd == nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "updates_disabled"})
		return
	}
	st := upd.Status()
	if !st.UpdateAvailable {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "no_update"})
		return
	}
	applyCtx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()
	if err := upd.Apply(applyCtx); err != nil {
		code := http.StatusInternalServerError
		switch {
		case errors.Is(err, selfupdater.ErrNoUpdate), errors.Is(err, selfupdater.ErrUpdateInProgress):
			code = http.StatusConflict
		case errors.Is(err, selfupdater.ErrInContainer), errors.Is(err, selfupdater.ErrNotWritable):
			code = http.StatusBadRequest
		}
		writeJSON(w, code, map[string]string{"error": updateErrorCode(err), "detail": err.Error()})
		return
	}
	log.Printf("update: применена версия %s, процесс перезапускается", st.LatestVersion)
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "restarting", "mode": "binary"})
}

// updateStatusJSON собирает ответ панели обновлений: поля статуса апдейтера
// (как в API go-selfupdater) плюс режим применения и фаза Docker OTA.
func updateStatusJSON(st selfupdater.Status, otaEnabled bool) map[string]any {
	mode := ""
	switch {
	case otaEnabled:
		mode = "docker"
	case st.CanSelfUpdate:
		mode = "binary"
	}
	resp := map[string]any{
		"current_version":  st.CurrentVersion,
		"latest_version":   st.LatestVersion,
		"update_available": st.UpdateAvailable,
		"in_container":     st.InContainer,
		"can_self_update":  st.CanSelfUpdate || otaEnabled,
		"release_url":      st.ReleaseURL,
		"release_notes":    st.ReleaseNotes,
		"changelog":        st.Changelog,
		"recent_releases":  st.RecentReleases,
		"last_checked_at":  st.LastCheckedAt,
		"last_error":       st.LastError,
		"update_mode":      mode,
	}
	if otaEnabled {
		resp["ota"] = readOTAStatus()
	} else if st.InContainer {
		resp["update_mode"] = "container"
	}
	return resp
}
