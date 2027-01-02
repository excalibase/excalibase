package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
)

// heldWorkload stops and starts a database only once released.
type heldWorkload struct {
	release chan struct{}
	fail    error
	crash   bool
}

func (h *heldWorkload) end() error {
	<-h.release
	if h.crash {
		panic("the stop broke")
	}
	return h.fail
}

func (h *heldWorkload) StopReplication(context.Context, string, string) error { return nil }
func (h *heldWorkload) Pause(context.Context, string, string) error           { return h.end() }
func (h *heldWorkload) Resume(context.Context, string, string) error          { return h.end() }
func (h *heldWorkload) WorkloadStopped(context.Context, string, string) (bool, error) {
	return true, nil
}

func slowLifecycleRouter(t *testing.T, status string, work *heldWorkload, conns int) (chi.Router, *storage.FileSystemStore) {
	t.Helper()
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pause := service.NewPauseService(service.PauseServiceConfig{
		Instances:     store,
		Pausers:       map[domain.DeploymentMode]provisioner.Pauser{domain.ModeK8s: work},
		EnginePausers: map[domain.DatabaseType]provisioner.Pauser{domain.MySQL: work},
	})
	if conns > 0 {
		pause.SetLeaseConns(conns)
	}
	for _, id := range []string{graceHandlerProject, "other"} {
		if err := store.Create(&domain.DatabaseInstance{ProjectID: id, OrgID: "org1", DBType: domain.PostgreSQL,
			DeploymentMode: domain.ModeK8s, Namespace: "org1-" + id, Status: status}); err != nil {
			t.Fatal(err)
		}
	}
	h := NewProvisioningHandler(nil, nil)
	h.SetPauseService(pause)
	h.SetInstanceStore(store)
	r := chi.NewRouter()
	r.Route("/api/provision", h.Routes)
	return r, store
}

func askLifecycle(r chi.Router, project, action string) *httptest.ResponseRecorder {
	ctx, hangUp := context.WithCancel(context.Background())
	defer hangUp()
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "POST", "/api/provision/"+project+"/"+action, nil))
	return w
}

// EXC-1652: a pause outlasts the proxies in front. Whoever waits is told in time that it goes on.
func TestASlowPauseOrResumeIsAnsweredAcceptedAndStillEnds(t *testing.T) {
	shortDeleteAnswerLimit(t, 50*time.Millisecond)
	for _, c := range []struct {
		engine                    domain.DatabaseType
		action, from, during, end string
	}{
		{domain.PostgreSQL, "pause", "ACTIVE", "PAUSING", "PAUSED"}, {domain.PostgreSQL, "resume", "PAUSED", "RESUMING", "ACTIVE"},
		{domain.MySQL, "pause", "ACTIVE", "PAUSING", "PAUSED"}, {domain.MySQL, "resume", "PAUSED", "RESUMING", "ACTIVE"},
	} {
		t.Run(string(c.engine)+" "+c.action, func(t *testing.T) {
			work := &heldWorkload{release: make(chan struct{})}
			r, store := slowLifecycleRouter(t, c.from, work, 0)
			row, _ := store.FindByProjectID(graceHandlerProject)
			row.DBType = c.engine
			if err := store.Update(row); err != nil {
				t.Fatal(err)
			}
			w := askLifecycle(r, graceHandlerProject, c.action)
			if w.Code != http.StatusAccepted || answeredStatus(t, w) != c.during {
				t.Fatalf("%d %s, want 202 %s", w.Code, w.Body, c.during)
			}
			close(work.release)
			waitForStatus(t, store, domain.ProvisioningStage(c.end))
		})
	}
}

// A script that waits for the end keeps today's answer when the end comes in time.
func TestAQuickPauseOrResumeStillAnswersItsEnd(t *testing.T) {
	for action, c := range map[string]struct{ from, end string }{"pause": {"ACTIVE", "PAUSED"}, "resume": {"PAUSED", "ACTIVE"}} {
		work := &heldWorkload{release: make(chan struct{})}
		close(work.release)
		r, _ := slowLifecycleRouter(t, c.from, work, 0)
		if w := askLifecycle(r, graceHandlerProject, action); w.Code != http.StatusOK || answeredStatus(t, w) != c.end {
			t.Errorf("%s: %d %s, want 200 %s", action, w.Code, w.Body, c.end)
		}
	}
}

// What fails after the answer stands on the project.
func TestAPauseThatFailsAfterItsAnswerSaysSoOnTheProject(t *testing.T) {
	shortDeleteAnswerLimit(t, 50*time.Millisecond)
	work := &heldWorkload{release: make(chan struct{}), fail: errors.New("pod still there")}
	r, store := slowLifecycleRouter(t, "ACTIVE", work, 0)
	if w := askLifecycle(r, graceHandlerProject, "pause"); w.Code != http.StatusAccepted {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	close(work.release)
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if inst, _ := store.FindByProjectID(graceHandlerProject); inst != nil && inst.FailureReason != "" {
			return
		}
	}
	t.Fatal("the failure is on no project")
}

// A panic in the stop is answered as a fault and does not end the server.
func TestAPauseThatPanicsIsAnsweredAndTheServerLives(t *testing.T) {
	work := &heldWorkload{release: make(chan struct{}), crash: true}
	close(work.release)
	r, _ := slowLifecycleRouter(t, "ACTIVE", work, 0)
	if w := askLifecycle(r, graceHandlerProject, "pause"); w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "broke") {
		t.Fatalf("%d %s, want 500 without the cause", w.Code, w.Body)
	}
}

// Asked twice at once: one stop, and nobody is told that a pause goes on that was never recorded.
func TestTwoSlowPausesAtOnceAreToldTheTruth(t *testing.T) {
	shortDeleteAnswerLimit(t, 50*time.Millisecond)
	work := &heldWorkload{release: make(chan struct{})}
	r, store := slowLifecycleRouter(t, "ACTIVE", work, 0)
	var codes [2]int
	var both sync.WaitGroup
	for i := range codes {
		both.Go(func() { codes[i] = askLifecycle(r, graceHandlerProject, "pause").Code })
	}
	both.Wait()
	for _, code := range codes {
		if code != http.StatusAccepted && code != http.StatusConflict {
			t.Errorf("answers %v, want 202 or 409", codes)
		}
	}
	close(work.release)
	waitForStatus(t, store, domain.StatusPaused)
}

// No free place: refused in time, and the project is not stopped later behind the caller's back.
func TestAPauseThatFindsNoPlaceIsRefusedAndNeverRuns(t *testing.T) {
	shortDeleteAnswerLimit(t, 4*time.Second)
	work := &heldWorkload{release: make(chan struct{})}
	r, store := slowLifecycleRouter(t, "ACTIVE", work, 3) // one place
	first := make(chan struct{})
	go func() { askLifecycle(r, "other", "pause"); close(first) }()
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if inst, _ := store.FindByProjectID("other"); inst != nil && inst.Status == "PAUSING" {
			break
		}
	}
	w := askLifecycle(r, graceHandlerProject, "pause")
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("no place: %d %s, want 503", w.Code, w.Body)
	}
	close(work.release)
	<-first
	time.Sleep(200 * time.Millisecond)
	if got := rowStatus(store); got != "ACTIVE" {
		t.Errorf("after the refusal the project is %s, want ACTIVE", got)
	}
}
