package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"jacorange/app"
)

// fakeDockerAPI поднимает заглушку Docker Engine API для проверки OTA:
// version, inspect нашего контейнера, pull образа helper и create/start.
// createStatus/startStatus — коды ответа на создание и запуск helper'а.
func fakeDockerAPI(t *testing.T, createStatus, startStatus int) *httptest.Server {
	t.Helper()
	const selfID = "0123456789ab"
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case p == "/version":
			_, _ = w.Write([]byte(`{"ApiVersion":"1.43"}`))
		case strings.HasSuffix(p, "/containers/"+selfID+"/json"):
			cfg := map[string]any{
				"Id": selfID,
				"Config": map[string]any{
					"Image": "ghcr.io/iahtoh/jacorange:latest",
					"Labels": map[string]string{
						"com.docker.compose.project":              "jacorange-test",
						"com.docker.compose.service":              "jacorange",
						"com.docker.compose.project.working_dir":  "/srv/project",
						"com.docker.compose.project.config_files": "/srv/project/docker-compose.yml",
					},
				},
				"Mounts": []map[string]string{{
					"Type":        "bind",
					"Source":      "/host/data",
					"Destination": dataDirInContainer(),
				}},
			}
			_ = json.NewEncoder(w).Encode(cfg)
		case strings.HasSuffix(p, "/images/create"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"Done"}`))
		case strings.HasSuffix(p, "/containers/create"):
			if createStatus != http.StatusCreated {
				w.WriteHeader(createStatus)
				_, _ = w.Write([]byte(`{"message":"create failed"}`))
				return
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"Id":"helper0000000000000000000000000000000000000000000000000000000000"}`))
		case strings.Contains(p, "/start"):
			w.WriteHeader(startStatus)
		case r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
}

// setupOTATest готовит сервер и окружение для вызова startDockerOTA: каталог
// данных (для файла статуса), id контейнера и адрес Docker API.
func setupOTATest(t *testing.T, api *httptest.Server) *Server {
	t.Helper()
	t.Setenv("JACORANGE_DATA_DIR", t.TempDir())
	t.Setenv("JACORANGE_SELF_CONTAINER_ID", "0123456789ab")
	t.Setenv("DOCKER_HOST", "tcp://"+strings.TrimPrefix(api.URL, "http://"))
	cfg := app.DefaultConfig()
	cfg.Update.Docker = true
	return &Server{Config: cfg}
}

// Успешный запуск: helper создан и запущен, мьютекс занят до конца операции,
// а после статуса done освобождается.
func TestStartDockerOTASuccess(t *testing.T) {
	api := fakeDockerAPI(t, http.StatusCreated, http.StatusNoContent)
	defer api.Close()
	srv := setupOTATest(t, api)

	env, err := srv.startDockerOTA(t.Context(), true)
	if err != nil {
		t.Fatalf("startDockerOTA: %v", err)
	}
	if env.Service != "jacorange" || env.Project != "jacorange-test" {
		t.Errorf("окружение compose распознано неверно: %+v", env)
	}
	if env.ConfigHostDir != "/host/data" {
		t.Errorf("хостовый каталог /data = %q", env.ConfigHostDir)
	}
	if st := readOTAStatus(); st.Phase != "starting" {
		t.Errorf("статус после запуска helper'а: %+v", st)
	}
	if srv.otaMu.TryLock() {
		srv.otaMu.Unlock()
		t.Fatal("мьютекс свободен, пока операция ещё идёт")
	}
	// Вторая попытка запуска во время операции — busy.
	if _, err := srv.startDockerOTA(t.Context(), true); err == nil {
		t.Fatal("повторный запуск во время операции должен быть отклонён")
	}

	// Helper завершился: статус done, watchOTA снимает блокировку.
	if err := writeOTAStatus("done", ""); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if srv.otaMu.TryLock() {
			srv.otaMu.Unlock()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("мьютекс не освободился после статуса done")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// Ошибка создания helper'а не должна навсегда оставлять OTA «занятой»:
// мьютекс освобождается, следующая попытка снова проходит TryLock, а причина
// остаётся в файле статуса.
func TestStartDockerOTAReleasesMutexOnCreateError(t *testing.T) {
	api := fakeDockerAPI(t, http.StatusInternalServerError, http.StatusNoContent)
	defer api.Close()
	srv := setupOTATest(t, api)

	env, err := srv.startDockerOTA(t.Context(), false)
	if err == nil {
		t.Fatalf("ожидалась ошибка create, получено окружение %+v", env)
	}
	if !strings.Contains(err.Error(), "create failed") {
		t.Errorf("неожиданная ошибка: %v", err)
	}
	if !srv.otaMu.TryLock() {
		t.Fatal("otaMu остался занят после ошибки create: следующая попытка получит «busy»")
	}
	srv.otaMu.Unlock()

	if st := readOTAStatus(); st.Phase != "failed" || !strings.Contains(st.Message, "create failed") {
		t.Errorf("статус OTA после ошибки create: %+v", st)
	}
}

// Ошибка запуска helper'а тоже освобождает мьютекс.
func TestStartDockerOTAReleasesMutexOnStartError(t *testing.T) {
	api := fakeDockerAPI(t, http.StatusCreated, http.StatusInternalServerError)
	defer api.Close()
	srv := setupOTATest(t, api)

	if _, err := srv.startDockerOTA(t.Context(), false); err == nil {
		t.Fatal("ожидалась ошибка start")
	}
	if !srv.otaMu.TryLock() {
		t.Fatal("otaMu остался занят после ошибки start")
	}
	srv.otaMu.Unlock()
}

// Локально собранный образ (без репозитория) обновить через compose pull
// нельзя: попытка отклоняется до создания helper'а, мьютекс свободен.
func TestStartDockerOTALocalImageRejected(t *testing.T) {
	const selfID = "0123456789ab"
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/version":
			_, _ = w.Write([]byte(`{"ApiVersion":"1.43"}`))
		case strings.HasSuffix(r.URL.Path, "/containers/"+selfID+"/json"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id": selfID,
				"Config": map[string]any{
					"Image": "jacorange:local",
					"Labels": map[string]string{
						"com.docker.compose.project":              "jacorange-test",
						"com.docker.compose.service":              "jacorange",
						"com.docker.compose.project.working_dir":  "/srv/project",
						"com.docker.compose.project.config_files": "/srv/project/docker-compose.yml",
					},
				},
				"Mounts": []map[string]string{{"Type": "bind", "Source": "/host/data", "Destination": dataDirInContainer()}},
			})
		default:
			t.Errorf("неожиданный вызов Docker API: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	srv := setupOTATest(t, api)

	if _, err := srv.startDockerOTA(t.Context(), true); err == nil || !strings.Contains(err.Error(), "locally built") {
		t.Fatalf("ожидалась ErrLocalImage, получили %v", err)
	}
	if !srv.otaMu.TryLock() {
		t.Fatal("otaMu остался занят после отказа по локальному образу")
	}
	srv.otaMu.Unlock()
}

// Окружение не compose-контейнер (нет меток) — ошибка, а не паника.
func TestLoadDockerEnvRequiresComposeLabels(t *testing.T) {
	const selfID = "0123456789ab"
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/version":
			_, _ = w.Write([]byte(`{"ApiVersion":"1.43"}`))
		case strings.HasSuffix(r.URL.Path, "/containers/"+selfID+"/json"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id":     selfID,
				"Config": map[string]any{"Image": "ghcr.io/iahtoh/jacorange:latest", "Labels": map[string]string{}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	srv := setupOTATest(t, api)

	if _, err := srv.startDockerOTA(t.Context(), true); err == nil || !strings.Contains(err.Error(), "docker compose") {
		t.Fatalf("ожидалась ошибка про compose, получили %v", err)
	}
}

// Каталог данных должен быть bind-mount'ом: иначе helper не сможет писать
// файл статуса туда, откуда мы его читаем.
func TestLoadDockerEnvRequiresBindMount(t *testing.T) {
	const selfID = "0123456789ab"
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/version":
			_, _ = w.Write([]byte(`{"ApiVersion":"1.43"}`))
		case strings.HasSuffix(r.URL.Path, "/containers/"+selfID+"/json"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id": selfID,
				"Config": map[string]any{
					"Image": "ghcr.io/iahtoh/jacorange:latest",
					"Labels": map[string]string{
						"com.docker.compose.project":              "jacorange-test",
						"com.docker.compose.service":              "jacorange",
						"com.docker.compose.project.working_dir":  "/srv/project",
						"com.docker.compose.project.config_files": "/srv/project/docker-compose.yml",
					},
				},
				"Mounts": []map[string]string{},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	srv := setupOTATest(t, api)

	if _, err := srv.startDockerOTA(t.Context(), true); err == nil || !strings.Contains(err.Error(), "bind mount") {
		t.Fatalf("ожидалась ошибка про bind mount, получили %v", err)
	}
}

// Тест: метка config_files с несколькими файлами через запятую разбирается в
// список путей (иначе helper передал бы «a.yml,b.yml» одним -f, и compose
// отказался бы работать).
func TestSplitComposeFiles(t *testing.T) {
	got := splitComposeFiles("/srv/c/compose.yml, /srv/c/compose.override.yml,")
	want := []string{"/srv/c/compose.yml", "/srv/c/compose.override.yml"}
	if len(got) != len(want) {
		t.Fatalf("получили %q, ожидали %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("[%d] = %q, ожидали %q", i, got[i], want[i])
		}
	}
	if len(splitComposeFiles("  ")) != 0 {
		t.Error("пустая метка должна давать пустой список")
	}
}
