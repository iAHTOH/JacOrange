package server

// Docker OTA: обновление образа в контейнере без ручного `docker compose pull`.
//
// Параметры Compose восстанавливаются по меткам текущего контейнера
// (com.docker.compose.project / service / project.config_files / working_dir).
// Вспомогательный контейнер с Docker-сокетом делает `compose pull` и
// `compose up -d --no-deps` для нашего сервиса; нас останавливает и
// пересоздаёт сам Docker, после чего поднимается процесс уже на новом образе.
//
// Файл статуса (.ota-status) и журнал helper'а (.ota-helper.log) лежат в
// каталоге данных (/data), смонтированном в оба контейнера по одному и тому же
// хостовому пути: helper пишет по хостовому пути, мы читаем по своему.
//
// Условия работы: контейнер, смонтированный /var/run/docker.sock (доступ к
// сокету — через group_add с GID группы docker на хосте), образ из реестра
// (имя с «/», иначе pull нечего делать) и update.docker: true в init.yaml.
// Всё это проверяется на месте, и при невыполнении панель просто показывает
// доступную версию.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ErrDockerUnavailable — сокет недоступен или окружение не распознано.
var ErrDockerUnavailable = errors.New("admin: docker socket unavailable")

// ErrDockerRunning — обновление уже выполняется (одна операция за раз).
var ErrDockerRunning = errors.New("admin: docker update already in progress")

// ErrLocalImage — образ собран локально без репозитория: pull не поможет.
var ErrLocalImage = errors.New("admin: locally built image without repository")

type dockerEnv struct {
	// Project — имя compose-проекта (com.docker.compose.project).
	Project string
	// Service — имя сервиса в compose (com.docker.compose.service).
	Service string
	// ComposeFiles — абсолютные пути compose-файлов (как их видит хост).
	// Метка com.docker.compose.project.config_files перечисляет их через
	// запятую, когда проект собирается из нескольких файлов (compose.yml +
	// compose.override.yml), а `docker compose -f a,b` не понимает списка в
	// одном флаге — каждый файл должен идти своим -f.
	ComposeFiles []string
	// WorkingDir — каталог проекта на хосте (bind-mount для helper'а).
	WorkingDir string
	// ConfigHostDir — хостовый каталог, смонтированный в контейнер как /data.
	// Нужен helper'у, чтобы писать файлы статуса туда, откуда их прочитаем мы.
	ConfigHostDir string
	// ContainerID — id нашего контейнера.
	ContainerID string
	// Image — образ, из которого мы запущены.
	Image string
}

type dockerVersion struct {
	APIVersion string `json:"ApiVersion"`
}

// dockerContainerInfo — подмножество /containers/{id}/json.
type dockerContainerInfo struct {
	ID     string `json:"Id"`
	Config struct {
		Image  string            `json:"Image"`
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
	// Mounts — смонтированные каталоги; нужны, чтобы найти хостовый путь
	// каталога данных (/data) для helper'а.
	Mounts []struct {
		Type        string `json:"Type"`
		Source      string `json:"Source"`
		Destination string `json:"Destination"`
	} `json:"Mounts"`
}

// dockerClient использует Docker API по Unix-сокету или TCP, заданному в DOCKER_HOST.
type dockerClient struct {
	client *http.Client
	host   string
	apiVer string
}

// newDockerClient запрашивает версию API. Недоступный Docker даёт ErrDockerUnavailable.
func newDockerClient() (*dockerClient, error) {
	host := strings.TrimSpace(os.Getenv("DOCKER_HOST"))
	if host == "" {
		host = "unix:///var/run/docker.sock"
	}
	var transport http.RoundTripper
	base := "http://docker"
	switch {
	case strings.HasPrefix(host, "unix://"):
		path := strings.TrimPrefix(host, "unix://")
		if _, err := os.Stat(path); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrDockerUnavailable, err)
		}
		transport = &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", path)
			},
		}
	case strings.HasPrefix(host, "tcp://"):
		base = "http://" + strings.TrimPrefix(host, "tcp://")
		transport = http.DefaultTransport
	default:
		base = host
		transport = http.DefaultTransport
	}
	// Обычные запросы ограничены 15 секундами. Docker может скачивать слои
	// несколько минут, для этого у операций свой клиент без общего таймаута.
	c := &dockerClient{
		client: &http.Client{Transport: transport, Timeout: 15 * time.Second},
		host:   base,
	}
	if err := c.detectVersion(context.Background()); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *dockerClient) url(path string) string {
	return c.host + "/v" + c.apiVer + path
}

// detectVersion запрашивает /version и фиксирует APIVersion.
func (c *dockerClient) detectVersion(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.host+"/version", nil)
	if err != nil {
		return err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrDockerUnavailable, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%w: /version status %d", ErrDockerUnavailable, resp.StatusCode)
	}
	var v dockerVersion
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
		return fmt.Errorf("%w: %w", ErrDockerUnavailable, err)
	}
	if v.APIVersion == "" {
		return fmt.Errorf("%w: empty ApiVersion", ErrDockerUnavailable)
	}
	c.apiVer = v.APIVersion
	return nil
}

func (c *dockerClient) inspect(ctx context.Context, id string) (*dockerContainerInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url("/containers/"+id+"/json"), nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("docker inspect: status %d", resp.StatusCode)
	}
	var info dockerContainerInfo
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		return nil, err
	}
	return &info, nil
}

type dockerCreateRequest struct {
	Image        string            `json:"Image"`
	Cmd          []string          `json:"Cmd"`
	Labels       map[string]string `json:"Labels,omitempty"`
	AttachStdout bool              `json:"AttachStdout"`
	AttachStderr bool              `json:"AttachStderr"`
	HostConfig   dockerHostConfig  `json:"HostConfig"`
}

// dockerHostConfig — HostConfig helper'а: сокет и каталог проекта.
type dockerHostConfig struct {
	Binds      []string `json:"Binds"`
	AutoRemove bool     `json:"AutoRemove"`
}

// pullImage скачивает образ. Docker Engine не тянет образ при создании
// контейнера, поэтому helper-образ (docker:cli) тянем явно.
func (c *dockerClient) pullImage(ctx context.Context, ref string) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	q := url.Values{}
	q.Set("fromImage", ref)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.url("/images/create")+"?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	// Клиент без общего Timeout: передача слоёв длится минуты (единственный
	// ограничитель — контекст операции).
	pullClient := &http.Client{Transport: c.client.Transport}
	resp, err := pullClient.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrDockerUnavailable, err)
	}
	defer resp.Body.Close()
	// Ответ — поток прогресса (JSON-кадры); дочитываем и выбрасываем.
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("docker pull %s: status %d", ref, resp.StatusCode)
	}
	return nil
}

// createAndStart запускает helper-контейнер и возвращает его id.
func (c *dockerClient) createAndStart(ctx context.Context, req *dockerCreateRequest) (string, error) {
	// Клиент без общего таймаута: на свежем образе create/start включают
	// создание RW-слоя и распаковку (может занять минуты).
	client := &http.Client{Transport: c.client.Transport}
	defer client.CloseIdleConnections()
	body, err := json.Marshal(req)
	if err != nil {
		return "", err
	}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.url("/containers/create"), strings.NewReader(string(body)))
	if err != nil {
		return "", err
	}
	hreq.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(hreq)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		var msg struct {
			Message string `json:"message"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&msg)
		return "", fmt.Errorf("docker create: status %d: %s", resp.StatusCode, msg.Message)
	}
	var created struct {
		ID string `json:"Id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		return "", err
	}
	if created.ID == "" {
		return "", errors.New("docker create: empty id")
	}
	sreq, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.url("/containers/"+created.ID+"/start"), nil)
	if err != nil {
		return "", err
	}
	resp2, err := client.Do(sreq)
	if err != nil {
		return "", err
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusNoContent && resp2.StatusCode != http.StatusNotModified {
		return "", fmt.Errorf("docker start: status %d", resp2.StatusCode)
	}
	return created.ID, nil
}

// removeBestEffort удаляет helper-контейнер (если он ещё существует).
func (c *dockerClient) removeBestEffort(ctx context.Context, id string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete,
		c.url("/containers/"+id+"?force=1"), nil)
	if err != nil {
		return
	}
	if resp, err := c.client.Do(req); err == nil {
		resp.Body.Close()
	}
}

// selfContainerID определяет id нашего контейнера по hostname/cgroup.
// В Docker hostname по умолчанию — короткий id контейнера.
func selfContainerID() (string, error) {
	if v := strings.TrimSpace(os.Getenv("JACORANGE_SELF_CONTAINER_ID")); v != "" {
		return v, nil
	}
	h, err := os.Hostname()
	if err != nil || h == "" {
		return "", errors.New("admin: cannot determine container id")
	}
	if len(h) == 12 && isHex(h) {
		return h, nil
	}
	if id := containerIDFromCgroup(); id != "" {
		return id, nil
	}
	return "", fmt.Errorf("admin: cannot determine container id from hostname %q", h)
}

// containerIDFromCgroup разбирает /proc/self/cgroup (docker создаёт
// .../docker/<id> или .../system.slice/docker-<id>.scope).
func containerIDFromCgroup() string {
	b, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		if i := strings.LastIndex(line, "docker-"); i >= 0 {
			rest := strings.TrimSuffix(line[i+len("docker-"):], ".scope")
			if len(rest) >= 12 && isHex(rest[:12]) {
				return rest[:12]
			}
		}
		if i := strings.LastIndex(line, "/docker/"); i >= 0 {
			rest := line[i+len("/docker/"):]
			if len(rest) >= 12 && isHex(rest[:12]) {
				return rest[:12]
			}
		}
	}
	return ""
}

func isHex(s string) bool {
	if len(s) == 0 {
		return false
	}
	for _, r := range s {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
			return false
		}
	}
	return true
}

func loadDockerEnv(ctx context.Context, c *dockerClient) (*dockerEnv, error) {
	id, err := selfContainerID()
	if err != nil {
		return nil, err
	}
	info, err := c.inspect(ctx, id)
	if err != nil {
		return nil, err
	}
	labels := info.Config.Labels
	key := func(k string) string { return strings.TrimSpace(labels[k]) }
	env := &dockerEnv{
		Project:      key("com.docker.compose.project"),
		Service:      key("com.docker.compose.service"),
		ComposeFiles: splitComposeFiles(key("com.docker.compose.project.config_files")),
		WorkingDir:   key("com.docker.compose.project.working_dir"),
		ContainerID:  info.ID,
		Image:        info.Config.Image,
	}
	if env.Project == "" || env.Service == "" || len(env.ComposeFiles) == 0 {
		return nil, errors.New("admin: container is not managed by docker compose")
	}
	if env.WorkingDir == "" {
		env.WorkingDir = filepath.Dir(env.ComposeFiles[0])
	}
	// Хостовый каталог, соответствующий /data, — из списка монтирований.
	for _, m := range info.Mounts {
		if m.Destination == dataDirInContainer() {
			env.ConfigHostDir = m.Source
			break
		}
	}
	if env.ConfigHostDir == "" {
		return nil, errors.New("admin: /data is not a bind mount; cannot share status with helper")
	}
	return env, nil
}

// splitComposeFiles разбирает значение метки config_files: пути через
// запятую, пустые элементы отбрасываются.
func splitComposeFiles(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// dataDirInContainer — каталог данных внутри контейнера (WORKDIR и том /data).
// Через него наш процесс и helper обмениваются файлами статуса OTA.
func dataDirInContainer() string {
	if v := strings.TrimSpace(os.Getenv("JACORANGE_DATA_DIR")); v != "" {
		return v
	}
	return "/data"
}

// imageHasRepository сообщает, что имя образа указывает на реестр
// (содержит «/»), т.е. образ можно получить через `docker compose pull`.
// Локальные сборки (jacorange:local, «<none>») репозитория не имеют.
func imageHasRepository(name string) bool {
	name = strings.TrimSpace(name)
	if name == "" || strings.HasPrefix(name, "<none>") {
		return false
	}
	// Отбрасываем тег, чтобы не спутать с репозиторием.
	if i := strings.LastIndex(name, ":"); i > strings.LastIndex(name, "/") {
		name = name[:i]
	}
	return strings.Contains(name, "/")
}

// shellQuote экранирует строку для безопасной передачи в sh.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// composeFlags собирает «-f 'путь'» для каждого compose-файла проекта.
func composeFlags(files []string) string {
	var b strings.Builder
	for _, f := range files {
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
		b.WriteString("-f " + shellQuote(f))
	}
	return b.String()
}

// otaNoNewImage — текст отказа, когда pull не принёс нового образа: до панели
// он доходит как сообщение фазы failed.
const otaNoNewImage = "образ не обновился: в реестре всё ещё прежняя версия — релиз мог ещё не успеть собраться, повторите через минуту"

// helperScript — скрипт для helper-контейнера: pull (если нужно) и пересоздание
// сервиса. Пути к Compose, статусу и журналу — хостовые, они смонтированы в
// helper как есть.
func (e *dockerEnv) helperScript(composeFiles []string, statusPath, logPath string, pull bool) string {
	flags := composeFlags(composeFiles)
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	b.WriteString("set -u\n")
	b.WriteString("umask 022\n")
	b.WriteString("status=" + shellQuote(statusPath) + "\n")
	// write_status <фаза> [сообщение]. Фазу помечаем владельцем (id процесса,
	// запустившего операцию): «done» от чужого запуска означает, что нас уже
	// пересоздали на новом образе, а не что операция только что закончилась.
	b.WriteString("write_status() {\n")
	b.WriteString("  printf '%s\\n%s\\n%s\\n' \"$1\" " + shellQuote(instanceID) + " \"${2:-}\" > \"$status.$$\" && mv -f \"$status.$$\" \"$status\"\n")
	b.WriteString("}\n")
	if pull {
		// Идентификаторы образов проекта до и после pull. Релиз на GitHub
		// появляется раньше, чем CI успеет собрать и опубликовать образ, и тогда
		// `compose pull` выходит с нулём и словом «Pulled» в журнале, не скачав
		// ничего нового, а `up -d` пересоздаёт контейнер на прежнем образе:
		// панель видит «контейнер пересоздан», версия не меняется, и обновление
		// приходится запускать второй раз. Сравнение до/после отличает этот
		// случай от настоящего обновления, и до `up -d` дело не доходит.
		b.WriteString("image_ids() {\n")
		b.WriteString("  for i in $1; do docker image inspect --format '{{.Id}}' \"$i\" 2>/dev/null || echo \"нет:$i\"; done\n")
		b.WriteString("}\n")
	}
	b.WriteString("{\n")
	b.WriteString("  cd " + shellQuote(e.WorkingDir) + " || { write_status failed; exit 1; }\n")
	if pull {
		b.WriteString("  write_status pulling || exit 1\n")
		b.WriteString("  images=$(docker compose " + flags + " config --images 2>/dev/null || true)\n")
		b.WriteString("  [ -n \"$images\" ] || images=" + shellQuote(e.Image) + "\n")
		b.WriteString("  before=$(image_ids \"$images\")\n")
		b.WriteString("  COMPOSE_PROGRESS=json COMPOSE_ANSI=never docker compose " + flags + " pull " + shellQuote(e.Service) + "\n")
		b.WriteString("  rc=$?\n")
		b.WriteString("  if [ $rc -ne 0 ]; then echo \"compose pull failed (rc=$rc)\"; write_status failed; exit 1; fi\n")
		b.WriteString("  after=$(image_ids \"$images\")\n")
		b.WriteString("  if [ \"$before\" = \"$after\" ]; then\n")
		b.WriteString("    echo \"образ не обновился: в реестре всё ещё прежний — $after\"\n")
		b.WriteString("    write_status failed " + shellQuote(otaNoNewImage) + "\n")
		b.WriteString("    exit 1\n")
		b.WriteString("  fi\n")
	}
	// prepared отмечает переход от загрузки образа к пересозданию контейнера.
	b.WriteString("  write_status prepared || exit 1\n")
	b.WriteString("  docker compose " + flags + " up -d --no-deps " + shellQuote(e.Service) + "\n")
	b.WriteString("  rc=$?\n")
	b.WriteString("  if [ $rc -ne 0 ]; then echo \"compose up failed (rc=$rc)\"; write_status failed; exit 1; fi\n")
	b.WriteString("} > " + shellQuote(logPath) + " 2>&1\n")
	b.WriteString("write_status done\n")
	return b.String()
}

type otaStatus struct {
	Phase   string `json:"phase"`
	Origin  string `json:"origin_instance,omitempty"`
	Message string `json:"message,omitempty"`
	// Mine — фазу записал этот же процесс. Файл статуса общий на все запуски
	// контейнера, поэтому «failed» или «prepared» от прошлого процесса — не
	// состояние текущей операции, а забытый след: панель не должна показывать
	// чужую ошибку и крутить прогресс после пересоздания контейнера.
	Mine bool `json:"mine"`
}

// active сообщает, что операция ещё идёт (контейнер вот-вот пересоздадут).
func (st otaStatus) active() bool {
	return st.Phase == "starting" || st.Phase == "pulling" || st.Phase == "prepared"
}

// otaLocalPaths — пути файлов статуса и журнала helper'а в наших каталогах.
func otaLocalPaths() (string, string) {
	dir := dataDirInContainer()
	return filepath.Join(dir, ".ota-status"), filepath.Join(dir, ".ota-helper.log")
}

// otaHelperPaths возвращает хостовые пути тех же файлов для helper'а.
func (e *dockerEnv) otaHelperPaths() (string, string) {
	return filepath.Join(e.ConfigHostDir, ".ota-status"), filepath.Join(e.ConfigHostDir, ".ota-helper.log")
}

// readOTAStatus читает файл статуса: фаза, идентификатор запустившего процесса
// и сообщение об ошибке. Нет файла — фаза idle.
func readOTAStatus() otaStatus {
	statusFile, logFile := otaLocalPaths()
	b, err := os.ReadFile(statusFile)
	if err != nil {
		return otaStatus{Phase: "idle"}
	}
	fields := strings.SplitN(strings.TrimSpace(string(b)), "\n", 3)
	st := otaStatus{Phase: fields[0]}
	if len(fields) > 1 {
		st.Origin = strings.TrimSpace(fields[1])
	}
	switch st.Phase {
	case "starting", "pulling", "prepared", "done":
	case "failed":
		if len(fields) == 3 {
			st.Message = strings.TrimSpace(fields[2])
		}
		if st.Message == "" {
			st.Message = otaLogTail(logFile)
		}
	default:
		return otaStatus{Phase: "idle"}
	}
	st.Mine = st.Origin == instanceID
	return st
}

// writeOTAStatus заменяет файл статуса целиком (предыдущий владелец мог быть
// другим процессом).
func writeOTAStatus(phase, message string) error {
	statusFile, _ := otaLocalPaths()
	f, err := os.CreateTemp(filepath.Dir(statusFile), ".ota-status-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := fmt.Fprintf(f, "%s\n%s\n%s\n", phase, instanceID, message)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), statusFile)
}

// otaLogTail — последние строки журнала helper'а: из них складывается
// сообщение об ошибке для панели.
func otaLogTail(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return ""
	}
	const logTailBytes = 16 << 10
	if _, err := f.Seek(max(0, info.Size()-logTailBytes), io.SeekStart); err != nil {
		return ""
	}
	b, _ := io.ReadAll(io.LimitReader(f, logTailBytes))
	return tailLines(string(b), 8)
}

func tailLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// updateInContainer сообщает, что процесс запущен в контейнере.
func updateInContainer() bool {
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return true
	}
	if _, err := os.Stat("/run/.containerenv"); err == nil {
		return true
	}
	if v := os.Getenv("IN_CONTAINER"); v == "1" || v == "true" {
		return true
	}
	return false
}

// dockerOTAEnabled сообщает, доступна ли Docker OTA в текущем окружении:
// update.docker включён, процесс в контейнере, сокет смонтирован и id
// контейнера определим. Дешёвая проверка (без запроса к демону) — вызывается
// при каждом рендере панели и перед применением обновления.
func (s *Server) dockerOTAEnabled() bool {
	if !s.GetConfig().Update.Docker {
		return false
	}
	if !updateInContainer() {
		return false
	}
	if v := strings.TrimSpace(os.Getenv("JACORANGE_UPDATE_DOCKER")); v == "0" {
		return false
	}
	// Проверяем наличие сокета (DOCKER_HOST может указывать на tcp).
	host := strings.TrimSpace(os.Getenv("DOCKER_HOST"))
	if host == "" {
		host = "unix:///var/run/docker.sock"
	}
	if strings.HasPrefix(host, "unix://") {
		if _, err := os.Stat(strings.TrimPrefix(host, "unix://")); err != nil {
			return false
		}
	}
	if _, err := selfContainerID(); err != nil {
		return false
	}
	return true
}

// startDockerOTA запускает OTA: проверяет окружение, создаёт helper и
// возвращает окружение. Блокировку otaMu снимает watchOTA по завершении.
func (s *Server) startDockerOTA(ctx context.Context, pull bool) (*dockerEnv, error) {
	if !s.otaMu.TryLock() {
		return nil, ErrDockerRunning
	}
	c, err := newDockerClient()
	if err != nil {
		s.otaMu.Unlock()
		return nil, err
	}
	env, err := loadDockerEnv(ctx, c)
	if err != nil {
		s.otaMu.Unlock()
		return nil, err
	}
	// Проверяем имя исходного образа для pull: локально собранный образ
	// (jacorange:local) обновить через compose pull нельзя.
	if !imageHasRepository(env.Image) {
		s.otaMu.Unlock()
		return nil, ErrLocalImage
	}
	helperImage := strings.TrimSpace(os.Getenv("JACORANGE_UPDATE_DOCKER_IMAGE"))
	if helperImage == "" {
		helperImage = "docker:cli"
	}
	// Helper видит файлы статуса по хостовым путям каталога данных.
	statusPath, logPath := env.otaHelperPaths()
	// Каталог проекта монтируется по своему хостовому пути, поэтому пути
	// compose-файлов из метки compose доступны как есть.
	script := env.helperScript(env.ComposeFiles, statusPath, logPath, pull)

	if err := writeOTAStatus("starting", ""); err != nil {
		s.otaMu.Unlock()
		return nil, fmt.Errorf("OTA: write status: %w", err)
	}
	req := &dockerCreateRequest{
		Image: helperImage,
		Cmd:   []string{"sh", "-c", script},
		Labels: map[string]string{
			"io.jacorange.ota": "1",
			"io.jacorange.for": env.ContainerID,
		},
		AttachStdout: true,
		AttachStderr: true,
		HostConfig: dockerHostConfig{
			// Каталог проекта — для compose (по хостовому пути, чтобы
			// compose-файлы существовали); каталог данных — файлы статуса по
			// тем же хостовым путям, что видим мы; сокет — управление Docker.
			Binds: []string{
				env.WorkingDir + ":" + env.WorkingDir,
				env.ConfigHostDir + ":" + env.ConfigHostDir,
				env.ConfigHostDir + ":" + dataDirInContainer(),
				"/var/run/docker.sock:/var/run/docker.sock",
			},
			AutoRemove: true,
		},
	}
	// Engine API не скачивает образ при create — тянем helper заранее.
	// Без образа helper'а create/start бессмыслен: не идём дальше при ошибке pull.
	pullErr := c.pullImage(ctx, helperImage)
	if pullErr != nil {
		reason := fmt.Sprintf("не удалось скачать образ helper %s: %v", helperImage, pullErr)
		log.Printf("OTA: %s", reason)
		_ = writeOTAStatus("failed", reason)
		s.otaMu.Unlock()
		return nil, errors.New(reason)
	}
	helperID, err := c.createAndStart(ctx, req)
	if err != nil {
		reason := err.Error()
		_ = writeOTAStatus("failed", reason)
		s.otaMu.Unlock()
		return nil, errors.New(reason)
	}
	log.Printf("OTA: запущен helper обновления %s (сервис %s)", shortID(helperID), env.Service)
	go s.watchOTA(c, helperID)
	return env, nil
}

// otaWatchInterval — как часто watchOTA перечитывает файл статуса. Переменная,
// а не константа, чтобы тесты не ждали секундами.
var otaWatchInterval = 2 * time.Second

// watchOTA опрашивает статус-файл операции.
//   - prepared — helper вот-вот выполнит up -d: нас пересоздадут, процесс
//     завершится по SIGTERM от Docker. Сами ничего не закрываем и helper не
//     трогаем: если пересоздание по какой-то причине не случится, процесс
//     должен продолжить работать с живой БД.
//   - done — helper завершился (контейнер, возможно, не пересоздавался):
//     операция окончена.
//   - failed — ошибка, показываем журнал helper'а.
func (s *Server) watchOTA(c *dockerClient, helperID string) {
	defer s.otaMu.Unlock()
	ctx := s.baseContext()
	ticker := time.NewTicker(otaWatchInterval)
	defer ticker.Stop()
	deadline := time.NewTimer(10 * time.Minute)
	defer deadline.Stop()
	preparedLogged := false
	for {
		select {
		case <-ctx.Done():
			log.Printf("OTA: остановка процесса — прекращаем ожидание helper'а")
			return
		case <-deadline.C:
			_ = writeOTAStatus("failed", "превышено время ожидания обновления (10 мин)")
			log.Printf("OTA: таймаут ожидания helper'а")
			c.removeBestEffort(context.Background(), helperID)
			return
		case <-ticker.C:
		}
		st := readOTAStatus()
		switch st.Phase {
		case "prepared":
			// Пересоздание выполняет helper через `up -d`; нас остановит
			// Docker. Перед этим останавливаем фоновые воркеры и P2P, чтобы
			// рестарт не застал их посреди работы.
			if !preparedLogged {
				log.Printf("OTA: helper готов пересоздать контейнер, ждём остановки процесса")
				s.stopForRestart()
				preparedLogged = true
			}
			continue
		case "done":
			// Helper закончил, а мы всё ещё живы — значит контейнер не
			// пересоздали и версия не сменилась. Если промолчать, панель так и
			// будет ждать смены версии с недоступной кнопкой; пишем отказ с
			// объяснением (пересоздание контейнера убило бы этот процесс, и
			// тогда до этой ветки дело бы не дошло).
			log.Printf("OTA: helper завершён, но контейнер не пересоздан — версия не изменилась")
			_ = writeOTAStatus("failed", "контейнер не пересоздан: версия не изменилась — повторите попытку")
			c.removeBestEffort(context.Background(), helperID)
			return
		case "failed":
			log.Printf("OTA: helper завершён (фаза %s)", st.Phase)
			c.removeBestEffort(context.Background(), helperID)
			return
		}
	}
}

func shortID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}
