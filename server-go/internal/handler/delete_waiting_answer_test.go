package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// hangingStop stops a database only once released.
type hangingStop struct {
	begun   chan struct{}
	release chan struct{}
	once    sync.Once
}

func (h *hangingStop) StopReplication(context.Context, string, string) error { return nil }
func (h *hangingStop) Pause(context.Context, string, string) error {
	h.once.Do(func() { close(h.begun) })
	<-h.release
	return nil
}
func (h *hangingStop) Resume(context.Context, string, string) error { return nil }
func (h *hangingStop) WorkloadStopped(context.Context, string, string) (bool, error) {
	return false, nil
}

// A DELETE without respond-async that only waits: 202 is answered once it stands on the project, where another
// server finds it; one that never got its turn is told that the project is busy.
func TestADeleteThatWaitsIsAnswered202OnlyOnceRecorded(t *testing.T) {
	for name, c := range map[string]struct {
		stuck  string
		code   int
		status string
	}{
		"no place is free":           {"other", http.StatusAccepted, string(domain.StatusPausing)},
		"its own pause stands still": {graceHandlerProject, http.StatusConflict, string(domain.StatusPausing)},
	} {
		t.Run(name, func(t *testing.T) {
			shortDeleteAnswerLimit(t, 4*time.Second)
			was := storage.PoolWait
			storage.PoolWait = 600 * time.Millisecond
			t.Cleanup(func() { storage.PoolWait = was })
			h := &hangingStop{begun: make(chan struct{}), release: make(chan struct{})}
			pauser := &waitingPauser{stop: h}
			r, store := graceRouter(t, pauser)
			if c.stuck != graceHandlerProject {
				_ = store.Create(&domain.DatabaseInstance{ProjectID: c.stuck, OrgID: "two", Status: "ACTIVE", DeploymentMode: domain.ModeK8s})
			}
			over := standsStill(t, pauser, h, c.stuck)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest("DELETE", "/api/provision/"+graceHandlerProject, nil))
			row, _ := store.FindByProjectID(graceHandlerProject)
			if w.Code != c.code || row.Status != c.status {
				t.Errorf("%d %s, the project reads %s", w.Code, w.Body.String(), row.Status)
			}
			var body map[string]any
			_ = json.Unmarshal(w.Body.Bytes(), &body)
			if on := row.PauseReason == service.PauseReasonDeletion; on != (body["deletionContinues"] == true) {
				t.Errorf("recorded %t, answered %v", on, body)
			}
			close(h.release)
			<-over
		})
	}
}

// standsStill begins a pause of the project that ends only once h is released; the channel then closes.
func standsStill(t *testing.T, pauser *waitingPauser, h *hangingStop, projectID string) chan struct{} {
	t.Helper()
	over := make(chan struct{})
	if started, err := pauser.StartPause(context.Background(), projectID, "manual", func(error) { close(over) }); !started || err != nil {
		t.Fatal(started, err)
	}
	<-h.begun
	return over
}

// waitingPauser is the real pause service with one place.
type waitingPauser struct {
	*service.PauseService
	stop *hangingStop
}

func (p *waitingPauser) useStore(store *storage.FileSystemStore) {
	p.PauseService = service.NewPauseService(service.PauseServiceConfig{Instances: store,
		Pausers: map[domain.DeploymentMode]provisioner.Pauser{domain.ModeK8s: p.stop}})
	p.SetLeaseConns(3)
}
