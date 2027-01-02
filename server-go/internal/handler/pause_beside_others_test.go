package handler

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1652: a resume asked while the pause still runs is refused in time, and does not undo the pause later.
func TestAResumeBesideASlowPauseIsRefusedAndNeverRuns(t *testing.T) {
	shortDeleteAnswerLimit(t, 3*time.Second)
	work := &heldWorkload{release: make(chan struct{})}
	r, store := slowLifecycleRouter(t, "ACTIVE", work, 0)
	paused := make(chan int, 1)
	go func() { paused <- askLifecycle(r, graceHandlerProject, "pause").Code }()
	waitForStatus(t, store, domain.StatusPausing)
	if w := askLifecycle(r, graceHandlerProject, "resume"); w.Code != http.StatusConflict {
		t.Errorf("resume beside a pause: %d %s, want 409", w.Code, w.Body)
	}
	if code := <-paused; code != http.StatusAccepted {
		t.Errorf("pause: %d, want 202", code)
	}
	close(work.release)
	waitForStatus(t, store, domain.StatusPaused)
	time.Sleep(300 * time.Millisecond)
	if got := rowStatus(store); got != string(domain.StatusPaused) {
		t.Errorf("the refused resume ran: %s", got)
	}
}

// EXC-1652: the caller read 202 PAUSING from a server that then stopped. Another server finishes the pause.
func TestAPauseAnsweredAcceptedIsFinishedByAnotherServer(t *testing.T) {
	shortDeleteAnswerLimit(t, 50*time.Millisecond)
	dead := &heldWorkload{release: make(chan struct{})}
	r, store := slowLifecycleRouter(t, "ACTIVE", dead, 0)
	if w := askLifecycle(r, graceHandlerProject, "pause"); w.Code != http.StatusAccepted || answeredStatus(t, w) != "PAUSING" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	alive := &heldWorkload{release: make(chan struct{})}
	close(alive.release)
	other := service.NewPauseService(service.PauseServiceConfig{Instances: store,
		Pausers: map[domain.DeploymentMode]provisioner.Pauser{domain.ModeK8s: alive}})
	pass := service.NewInterruptedWork(agedStore{store}, other, other, nil)
	pass.RunOnce(context.Background())
	if got := rowStatus(store); got != string(domain.StatusPaused) {
		t.Fatalf("after the other server's look the project is %s, want PAUSED", got)
	}
}

// agedStore shows every row as last written a minute ago: the pass leaves one alone for 15 seconds.
type agedStore struct{ *storage.FileSystemStore }

func aged(inst *domain.DatabaseInstance) *domain.DatabaseInstance {
	if inst == nil {
		return nil
	}
	old := *inst
	old.UpdatedAt = &domain.FlexTime{Time: time.Now().Add(-time.Minute)}
	return &old
}

func (s agedStore) FindAll() ([]*domain.DatabaseInstance, error) {
	rows, err := s.FileSystemStore.FindAll()
	for i := range rows {
		rows[i] = aged(rows[i])
	}
	return rows, err
}

func (s agedStore) FindByProjectID(id string) (*domain.DatabaseInstance, error) {
	inst, err := s.FileSystemStore.FindByProjectID(id)
	return aged(inst), err
}
