package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/warmpool"
)

// projectWaker is the wake service: it answers by project and can be held open.
type projectWaker struct {
	calls   atomic.Int32
	release chan struct{}
	address string
	err     error
	// ctxErr is the context's error when the wake ended.
	ctxErr atomic.Value
}

func (p *projectWaker) WakeProject(ctx context.Context, projectID string) (string, error) {
	p.calls.Add(1)
	if p.release != nil {
		<-p.release
	}
	if err := ctx.Err(); err != nil {
		p.ctxErr.Store(err)
	}
	return p.address, p.err
}

func wakeRequest(t *testing.T, h *ProjectWakeHandler, project string, ctx context.Context) *httptest.ResponseRecorder {
	t.Helper()
	router := chi.NewRouter()
	router.Post("/api/provision/{projectId}/wake", h.Wake)
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/provision/"+project+"/wake", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func wakeState(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		State string `json:"state"`
		Error string `json:"error"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatalf("body %q: %v", rec.Body.String(), err)
	}
	return body.State
}

func newProjectWake(t *testing.T, waker ProjectWaker, wait time.Duration) *ProjectWakeHandler {
	t.Helper()
	h, err := NewProjectWakeHandler(waker, wait)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestProjectWake_AWokenDatabaseAnswersAwake(t *testing.T) {
	waker := &projectWaker{address: "10.0.0.1:5432"}
	rec := wakeRequest(t, newProjectWake(t, waker, time.Second), "proj-a", context.Background())
	if rec.Code != http.StatusOK || wakeState(t, rec) != "awake" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "10.0.0.1") {
		t.Fatalf("the answer names the database's address: %s", rec.Body)
	}
}

// A project nothing sleeps for is told so: the engine's failure is not a sleep.
func TestProjectWake_AProjectNothingSleepsForAnswersNotAsleep(t *testing.T) {
	waker := &projectWaker{err: fmt.Errorf("route: %w", storage.ErrNoWakerRoute)}
	rec := wakeRequest(t, newProjectWake(t, waker, time.Second), "proj-a", context.Background())
	if rec.Code != http.StatusOK || wakeState(t, rec) != "not_asleep" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestProjectWake_ADatabaseThatCannotWakeYetAnswersWakingWithRetryAfter(t *testing.T) {
	waker := &projectWaker{err: fmt.Errorf("%w: busy", warmpool.ErrWakeWait)}
	rec := wakeRequest(t, newProjectWake(t, waker, time.Second), "proj-a", context.Background())
	if rec.Code != http.StatusAccepted || wakeState(t, rec) != "waking" || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("%d %v %s", rec.Code, rec.Header(), rec.Body)
	}
}

func TestProjectWake_AFailedWakeAnswers502WithoutTheCause(t *testing.T) {
	waker := &projectWaker{err: errors.New("resize refused on node-7 for 10.1.2.3")}
	rec := wakeRequest(t, newProjectWake(t, waker, time.Second), "proj-a", context.Background())
	if rec.Code != http.StatusBadGateway || strings.Contains(rec.Body.String(), "node-7") || strings.Contains(rec.Body.String(), "10.1.2.3") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

// A wake that outlasts the wait answers 202 and keeps running; the next ask joins it.
func TestProjectWake_ASlowWakeAnswers202AndTheNextAskJoinsIt(t *testing.T) {
	waker := &projectWaker{release: make(chan struct{}), address: "10.0.0.1:5432"}
	h := newProjectWake(t, waker, 30*time.Millisecond)
	first := wakeRequest(t, h, "proj-a", context.Background())
	if first.Code != http.StatusAccepted || first.Header().Get("Retry-After") == "" || wakeState(t, first) != "waking" {
		t.Fatalf("%d %v %s", first.Code, first.Header(), first.Body)
	}
	second := wakeRequest(t, h, "proj-a", context.Background())
	if second.Code != http.StatusAccepted {
		t.Fatalf("second ask: %d %s", second.Code, second.Body)
	}
	if n := waker.calls.Load(); n != 1 {
		t.Fatalf("the second ask started its own wake: %d calls", n)
	}
	close(waker.release)
	deadline := time.Now().Add(2 * time.Second)
	for {
		third := wakeRequest(t, h, "proj-a", context.Background())
		if third.Code == http.StatusOK && wakeState(t, third) == "awake" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("never answered awake: %d %s", third.Code, third.Body)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Control for the join: another project's wake is its own.
func TestProjectWake_AnotherProjectsWakeIsItsOwn(t *testing.T) {
	waker := &projectWaker{release: make(chan struct{})}
	h := newProjectWake(t, waker, 30*time.Millisecond)
	wakeRequest(t, h, "proj-a", context.Background())
	wakeRequest(t, h, "proj-b", context.Background())
	if n := waker.calls.Load(); n != 2 {
		t.Fatalf("calls %d", n)
	}
	close(waker.release)
}

// An engine that hangs up does not cut the wake half way.
func TestProjectWake_ACallerThatHangsUpDoesNotCancelTheWake(t *testing.T) {
	waker := &projectWaker{release: make(chan struct{})}
	h := newProjectWake(t, waker, 5*time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); wakeRequest(t, h, "proj-a", ctx) }()
	time.Sleep(30 * time.Millisecond)
	cancel()
	wg.Wait()
	close(waker.release)
	time.Sleep(50 * time.Millisecond)
	if err := waker.ctxErr.Load(); err != nil {
		t.Fatalf("the wake was cancelled: %v", err)
	}
}

func TestProjectWake_NeedsAWaker(t *testing.T) {
	if _, err := NewProjectWakeHandler(nil, time.Second); err == nil {
		t.Fatal("no waker accepted")
	}
	if _, err := NewProjectWakeHandler(&projectWaker{}, 0); err == nil {
		t.Fatal("no wait accepted")
	}
}
