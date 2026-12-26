package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"jacorange/app"
)

func TestBeforeRestartInvokesShutdownHookOnce(t *testing.T) {
	s := &Server{Config: app.DefaultConfig()}
	var calls atomic.Int32
	s.SetRestartHook(func() { calls.Add(1) })
	if err := s.beforeRestart(); err != nil {
		t.Fatalf("beforeRestart: %v", err)
	}
	if err := s.beforeRestart(); err != nil {
		t.Fatalf("second beforeRestart: %v", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("restart hook calls = %d, want 1", got)
	}
}

func TestStartDockerOTADoesNotCreateHelperAfterPullFailure(t *testing.T) {
	const selfID = "0123456789ab"
	var created atomic.Bool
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
				"Mounts": []map[string]string{{"Type": "bind", "Source": "/host/data", "Destination": dataDirInContainer()}},
			})
		case strings.HasSuffix(r.URL.Path, "/images/create"):
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"message":"registry down"}`))
		case strings.HasSuffix(r.URL.Path, "/containers/create"):
			created.Store(true)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"Id":"helper"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	srv := setupOTATest(t, api)

	if _, err := srv.startDockerOTA(t.Context(), true); err == nil || !strings.Contains(err.Error(), "helper") {
		t.Fatalf("expected pull failure, got %v", err)
	}
	if created.Load() {
		t.Fatal("createAndStart was called despite pull failure")
	}
	if !srv.otaMu.TryLock() {
		t.Fatal("otaMu remained locked after pull failure")
	}
	srv.otaMu.Unlock()
	st := readOTAStatus()
	if st.Phase != "failed" || !strings.Contains(st.Message, "helper") {
		t.Fatalf("status after pull failure = %+v", st)
	}
}

func TestWatchOTAExitsOnShutdownContext(t *testing.T) {
	api := fakeDockerAPI(t, http.StatusCreated, http.StatusNoContent)
	defer api.Close()
	srv := setupOTATest(t, api)

	old := otaWatchInterval
	otaWatchInterval = 5 * time.Millisecond
	defer func() { otaWatchInterval = old }()

	ctx, cancel := context.WithCancel(context.Background())
	srv.SetBaseContext(ctx)
	if err := writeOTAStatus("pulling", ""); err != nil {
		t.Fatal(err)
	}
	c, err := newDockerClient()
	if err != nil {
		t.Fatalf("newDockerClient: %v", err)
	}
	srv.otaMu.Lock()
	finished := make(chan struct{})
	go func() {
		srv.watchOTA(c, "helper000000000000")
		close(finished)
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("watchOTA did not stop on shutdown context")
	}
	if !srv.otaMu.TryLock() {
		t.Error("watchOTA did not release otaMu on shutdown")
	} else {
		srv.otaMu.Unlock()
	}
}

func TestWatchOTAPreparedStopsWorkersAndThenShutdown(t *testing.T) {
	api := fakeDockerAPI(t, http.StatusCreated, http.StatusNoContent)
	defer api.Close()
	srv := setupOTATest(t, api)

	old := otaWatchInterval
	otaWatchInterval = 5 * time.Millisecond
	defer func() { otaWatchInterval = old }()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv.SetBaseContext(ctx)
	var calls atomic.Int32
	srv.SetRestartHook(func() { calls.Add(1) })
	if err := writeOTAStatus("prepared", ""); err != nil {
		t.Fatal(err)
	}
	c, err := newDockerClient()
	if err != nil {
		t.Fatalf("newDockerClient: %v", err)
	}
	srv.otaMu.Lock()
	finished := make(chan struct{})
	go func() {
		srv.watchOTA(c, "helper000000000000")
		close(finished)
	}()
	deadline := time.Now().Add(2 * time.Second)
	for calls.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("prepared phase did not invoke restart hook")
		}
		time.Sleep(2 * time.Millisecond)
	}
	time.Sleep(30 * time.Millisecond)
	if got := calls.Load(); got != 1 {
		t.Fatalf("restart hook calls = %d, want 1", got)
	}
	cancel()
	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("watchOTA did not exit after cancel")
	}
}
