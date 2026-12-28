package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// Фоновый прогон парсера привязан к lifecycle-контексту сервера и WaitGroup:
// — обрыв HTTP-клиента (r.Context) его не отменяет;
// — отмена базового контекста сервера доходит до парсера;
// — Server.Wait ждёт завершения обработчика (и его транзакций), даже если
//
//	http.Server.Shutdown уже истёк.
func TestCronRunLifecycleTiedToServerContextAndWaitGroup(t *testing.T) {
	s := &Server{Runs: newRunStore("")}
	base, cancelBase := context.WithCancel(context.Background())
	defer cancelBase()
	s.SetBaseContext(base)

	started := make(chan struct{})
	release := make(chan struct{})
	finished := make(chan string, 1)

	h := s.recordCronRuns(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-cronCtx(r).Done()
		<-release
		_, _ = w.Write([]byte(`{"status":"ok","fetched":1}`))
		finished <- cronCtx(r).Err().Error()
	}))

	reqCtx, disconnect := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodGet, "/cron/kinozal/parse", nil).WithContext(reqCtx)
	go h.ServeHTTP(httptest.NewRecorder(), req)
	defer disconnect()

	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("handler never started")
	}
	// Клиент отключился — парсинг должен продолжиться.
	disconnect()
	select {
	case reason := <-finished:
		t.Fatalf("request disconnect cancelled the parse: %s", reason)
	case <-time.After(40 * time.Millisecond):
	}

	// Отключение базового контекста сервера должно дойти до cronCtx.
	cancelBase()

	waited := make(chan struct{})
	go func() { s.Wait(); close(waited) }()
	select {
	case <-waited:
		t.Fatal("Server.Wait returned before the cron handler finished")
	case <-time.After(60 * time.Millisecond):
	}

	close(release)
	select {
	case reason := <-finished:
		if reason != context.Canceled.Error() {
			t.Errorf("cronCtx.Err() = %q, want context canceled from base context", reason)
		}
	case <-time.After(time.Second):
		t.Fatal("handler did not finish after release")
	}
	select {
	case <-waited:
	case <-time.After(time.Second):
		t.Fatal("Server.Wait did not return after the cron handler finished")
	}
}
