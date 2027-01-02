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
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// slowPauser stops a project only once released, as a stop that waits for a long backup does.
type slowPauser struct {
	pausingStub
	release chan struct{}
}

func (p *slowPauser) PauseForDeletion(ctx context.Context, projectID string, stopApps func(context.Context) error) error {
	<-p.release
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return p.pausingStub.PauseForDeletion(ctx, projectID, stopApps)
}

// A delete that outlasts the proxies in front would be shown to the caller as their error page although it
// goes on: it is answered 202 before they give up, and still runs to its end.
func TestASlowDeleteIsAnsweredAcceptedAndStillEnds(t *testing.T) {
	shortDeleteAnswerLimit(t, 20*time.Millisecond)
	pauser := &slowPauser{release: make(chan struct{})}
	r, store := graceRouter(t, pauser)

	// The caller's connection ends with the answer; the delete must not end with it.
	ctx, hangUp := context.WithCancel(context.Background())
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "DELETE", "/api/provision/"+graceHandlerProject, nil))
	hangUp()

	if w.Code != http.StatusAccepted {
		t.Fatalf("delete: %d %s, want 202", w.Code, w.Body.String())
	}
	var body map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if body["projectId"] != graceHandlerProject || body["deletionContinues"] != true || body["message"] != deletionStillRunning {
		t.Fatalf("body = %v", body)
	}
	close(pauser.release)
	waitForStatus(t, store, domain.StatusPendingDeletion)
}

func TestASlowDeleteNowIsAnsweredAcceptedAndStillEnds(t *testing.T) {
	shortDeleteAnswerLimit(t, 20*time.Millisecond)
	g := newDeleteNowRig(t)
	stopper := &heldStopper{release: make(chan struct{})}
	g.svc.SetProjectWorkloadStopper(stopper)

	w := g.delete(`{"deleteNow": true, "confirm": "grace-h"}`)

	if w.Code != http.StatusAccepted {
		t.Fatalf("delete now: %d %s, want 202", w.Code, w.Body.String())
	}
	close(stopper.release)
	deadline := time.After(5 * time.Second)
	for g.status() != "GONE" || g.auditCount() != 1 {
		select {
		case <-deadline:
			t.Fatalf("after the answer: row %s, %d audit entries", g.status(), g.auditCount())
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// EXC-1542: who does not wait is answered once the deletion is recorded, however long the apps take to stop.
func TestDeleteNowIsAnsweredBeforeItsAppsAreStopped(t *testing.T) {
	g := newDeleteNowRig(t)
	stopper := &heldStopper{release: make(chan struct{})}
	letStop := sync.OnceFunc(func() { close(stopper.release) })
	t.Cleanup(letStop)
	g.svc.SetProjectWorkloadStopper(stopper)

	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() { answer <- g.delete(`{"deleteNow": true, "confirm": "grace-h"}`, "Prefer", "respond-async") }()
	var w *httptest.ResponseRecorder
	select {
	case w = <-answer:
	case <-time.After(5 * time.Second):
		t.Fatalf("no answer while the apps stop; the project reads %s", g.status())
	}
	if w.Code != http.StatusAccepted || g.status() != string(domain.StatusDeleting) {
		t.Fatalf("got %d %s, row %s; want 202 and DELETING", w.Code, w.Body.String(), g.status())
	}
	letStop()
	(*g.runs)[0]()
	if got := g.status(); got != "GONE" {
		t.Fatalf("after the teardown the row is %s, want gone", got)
	}
}

// heldStopper stops a project's apps only once released.
type heldStopper struct{ release chan struct{} }

func (s *heldStopper) StopProjectWorkloads(context.Context, string) error {
	<-s.release
	return nil
}

func (s *heldStopper) RestartFunctionRuntime(context.Context, string) error { return nil }

func (g *deleteNowRig) auditCount() int {
	g.audit.mu.Lock()
	defer g.audit.mu.Unlock()
	return len(g.audit.entries)
}

func waitForStatus(t *testing.T, store *storage.FileSystemStore, want domain.ProvisioningStage) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		if inst, _ := store.FindByProjectID(graceHandlerProject); inst != nil && inst.Status == string(want) {
			return
		}
		select {
		case <-deadline:
			t.Fatalf("the delete did not reach %s", want)
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func shortDeleteAnswerLimit(t *testing.T, limit time.Duration) {
	t.Helper()
	before := answerLimit
	answerLimit = limit
	t.Cleanup(func() { answerLimit = before })
}

// Delete now tears the project down on the context it is given: the caller hanging up must not end it half way.
func TestADeleteIsNotCancelledByTheCallerHangingUp(t *testing.T) {
	ctx, hangUp := context.WithCancel(context.Background())
	hangUp()
	r := httptest.NewRequestWithContext(ctx, "DELETE", "/api/provision/"+graceHandlerProject, nil)

	_, ended, err := withinAnswerLimit(r, "deprovision", func(work context.Context) (*domain.DatabaseInstance, error) {
		return nil, work.Err()
	})

	if !ended || err != nil {
		t.Fatalf("ended=%v err=%v, want a delete that ran uncancelled", ended, err)
	}
}

func TestAPanicInADeleteIsAnErrorNotTheServersEnd(t *testing.T) {
	r := httptest.NewRequest("DELETE", "/api/provision/"+graceHandlerProject, nil)

	_, ended, err := withinAnswerLimit(r, "deprovision", func(context.Context) (*domain.DatabaseInstance, error) {
		panic("boom")
	})

	if !ended || err == nil {
		t.Fatalf("ended=%v err=%v, want the panic as an error", ended, err)
	}
}
