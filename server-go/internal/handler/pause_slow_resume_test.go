package handler

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
)

// EXC-1652: No free place: a resume is refused in time, and the project does not start, and cost, later.
func TestAResumeThatFindsNoPlaceIsRefusedAndNeverRuns(t *testing.T) {
	shortDeleteAnswerLimit(t, 4*time.Second)
	work := &heldWorkload{release: make(chan struct{})}
	r, store := slowLifecycleRouter(t, "PAUSED", work, 3) // one place
	first := make(chan struct{})
	go func() { askLifecycle(r, "other", "resume"); close(first) }()
	waitForProject(t, store, "other", domain.StatusResuming)
	if w := askLifecycle(r, graceHandlerProject, "resume"); w.Code != http.StatusServiceUnavailable {
		t.Errorf("no place: %d %s, want 503", w.Code, w.Body)
	}
	close(work.release)
	<-first
	time.Sleep(200 * time.Millisecond)
	if got := rowStatus(store); got != "PAUSED" {
		t.Errorf("after the refusal the project is %s, want PAUSED", got)
	}
}

// Two resumes at once: one start, each told 202 or 409, and the project runs at the end.
func TestTwoSlowResumesAtOnceAreToldTheTruth(t *testing.T) {
	shortDeleteAnswerLimit(t, 50*time.Millisecond)
	work := &heldWorkload{release: make(chan struct{})}
	r, store := slowLifecycleRouter(t, "PAUSED", work, 0)
	var codes [2]int
	var both sync.WaitGroup
	for i := range codes {
		both.Go(func() { codes[i] = askLifecycle(r, graceHandlerProject, "resume").Code })
	}
	both.Wait()
	accepted := 0
	for _, code := range codes {
		if code == http.StatusAccepted {
			accepted++
		} else if code != http.StatusConflict {
			t.Errorf("answers %v, want 202 or 409", codes)
		}
	}
	if accepted == 0 {
		t.Errorf("answers %v: nobody was told that it goes on", codes)
	}
	close(work.release)
	waitForStatus(t, store, domain.StatusActive)
}

// The server that answered 202 RESUMING is lost: another one ends the resume.
func TestAResumeAnsweredAcceptedIsFinishedByAnotherServer(t *testing.T) {
	shortDeleteAnswerLimit(t, 50*time.Millisecond)
	r, store := slowLifecycleRouter(t, "PAUSED", &heldWorkload{release: make(chan struct{})}, 0)
	if w := askLifecycle(r, graceHandlerProject, "resume"); w.Code != http.StatusAccepted || answeredStatus(t, w) != "RESUMING" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	alive := &heldWorkload{release: make(chan struct{})}
	close(alive.release)
	other := service.NewPauseService(service.PauseServiceConfig{Instances: store,
		Pausers: map[domain.DeploymentMode]provisioner.Pauser{domain.ModeK8s: alive}})
	service.NewInterruptedWork(agedStore{store}, other, other, nil).RunOnce(context.Background())
	if got := rowStatus(store); got != string(domain.StatusActive) {
		t.Fatalf("after the other server's look the project is %s, want ACTIVE", got)
	}
}

// What fails after the 202 stands on the project, and the customer gets out by asking again, without staff.
func TestAfterAFailureBehindTheAnswerTheCustomerGetsOut(t *testing.T) {
	for _, c := range []struct{ name, from, asked, then, end string }{
		{"a failed pause is resumed", "ACTIVE", "pause", "resume", "ACTIVE"},
		{"a failed pause is paused again", "ACTIVE", "pause", "pause", "PAUSED"},
		{"a failed resume is resumed again", "PAUSED", "resume", "resume", "ACTIVE"},
	} {
		t.Run(c.name, func(t *testing.T) {
			shortDeleteAnswerLimit(t, 50*time.Millisecond)
			work := &heldWorkload{release: make(chan struct{}), fail: errors.New("pod still there")}
			r, store := slowLifecycleRouter(t, c.from, work, 0)
			if w := askLifecycle(r, graceHandlerProject, c.asked); w.Code != http.StatusAccepted {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			close(work.release)
			waitForFailure(t, store)
			// A server that works: the same row, a database that can be stopped and started.
			well := &heldWorkload{release: make(chan struct{})}
			close(well.release)
			again := service.NewPauseService(service.PauseServiceConfig{Instances: store,
				Pausers: map[domain.DeploymentMode]provisioner.Pauser{domain.ModeK8s: well}})
			ask := again.Pause
			if c.then == "resume" {
				ask = func(ctx context.Context, id, _ string) error { return again.Resume(ctx, id) }
			}
			if err := ask(context.Background(), graceHandlerProject, domain.PauseReasonManual); err != nil {
				t.Fatal(err)
			}
			if got := rowStatus(store); got != c.end {
				t.Errorf("the project is %s, want %s", got, c.end)
			}
		})
	}
}

func waitForFailure(t *testing.T, store *storage.FileSystemStore) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if inst, _ := store.FindByProjectID(graceHandlerProject); inst != nil && inst.FailureReason != "" {
			return
		}
	}
	t.Fatal("the failure is on no project")
}

func waitForProject(t *testing.T, store *storage.FileSystemStore, id string, want domain.ProvisioningStage) {
	t.Helper()
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if inst, _ := store.FindByProjectID(id); inst != nil && inst.Status == string(want) {
			return
		}
	}
	t.Fatalf("%s never became %s", id, want)
}

// A delete asked while a pause runs on behind its 202 is refused in time and not done later; asked again once paused, it goes.
func TestADeleteBesideASlowPauseIsRefusedAndNotDoneLater(t *testing.T) {
	shortDeleteAnswerLimit(t, 50*time.Millisecond)
	work := &heldWorkload{release: make(chan struct{})}
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mock := k8s.NewMockClient()
	svc := service.NewProvisioningService(store, provisioner.NewFactory(provisioner.NewPostgreSQLProvisioner(mock, "")), mock)
	pause := service.NewPauseService(service.PauseServiceConfig{Instances: store,
		Pausers: map[domain.DeploymentMode]provisioner.Pauser{domain.ModeK8s: work}})
	svc.SetDeletionPauser(pause)
	if err := store.Create(&domain.DatabaseInstance{ProjectID: graceHandlerProject, OrgID: "org1", DBType: domain.PostgreSQL,
		DeploymentMode: domain.ModeK8s, Namespace: "org1-" + graceHandlerProject, Status: "ACTIVE"}); err != nil {
		t.Fatal(err)
	}
	h := NewProvisioningHandler(svc, nil)
	h.SetPauseService(pause)
	h.SetInstanceStore(store)
	r := chi.NewRouter()
	r.Route("/api/provision", h.Routes)
	w := askLifecycle(r, graceHandlerProject, "pause")
	if w.Code != http.StatusAccepted {
		t.Fatalf("pause: %d %s, want 202", w.Code, w.Body)
	}
	answerLimit = 4 * time.Second
	if w := doRequest(r, "DELETE", "/api/provision/"+graceHandlerProject, ""); w.Code != http.StatusConflict {
		t.Errorf("delete beside a pause: %d %s, want 409", w.Code, w.Body)
	}
	close(work.release)
	waitForStatus(t, store, domain.StatusPaused)
	time.Sleep(300 * time.Millisecond)
	if got := rowStatus(store); got != string(domain.StatusPaused) {
		t.Errorf("the refused delete went on: %s", got)
	}
	if w := doRequest(r, "DELETE", "/api/provision/"+graceHandlerProject, ""); w.Code != http.StatusAccepted {
		t.Errorf("delete once paused: %d %s, want 202", w.Code, w.Body)
	}
	waitForStatus(t, store, domain.StatusPendingDeletion)
}
