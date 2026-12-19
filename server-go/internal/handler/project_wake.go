package handler

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/logsafe"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/warmpool"
)

const (
	// wakeRetryAfterSeconds is what a client still waiting for the database is told to wait.
	wakeRetryAfterSeconds = 3
	wakeStateAwake        = "awake"
	wakeStateNotAsleep    = "not_asleep"
	wakeStateWaking       = "waking"
)

// ProjectWaker wakes the database a project's sleep put to rest.
type ProjectWaker interface {
	WakeProject(ctx context.Context, projectID string) (string, error)
}

// ProjectWakeHandler lets the engine wake a sleeping serverless database it
// reaches without the waker: the engine connects to the database's own Service,
// where a client on the public port is held by the waker. It answers within a
// short wait; a wake that takes longer carries on and the next ask joins it.
type ProjectWakeHandler struct {
	waker ProjectWaker
	wait  time.Duration

	mu       sync.Mutex
	inflight map[string]*projectWake
}

// projectWake is one project's wake under way; every ask for it shares it.
type projectWake struct {
	done chan struct{}
	err  error
}

// NewProjectWakeHandler returns the handler; each ask waits up to wait for the wake.
func NewProjectWakeHandler(waker ProjectWaker, wait time.Duration) (*ProjectWakeHandler, error) {
	if waker == nil || wait <= 0 {
		return nil, errors.New("project wake handler: needs the wake and how long to wait for it")
	}
	return &ProjectWakeHandler{waker: waker, wait: wait, inflight: map[string]*projectWake{}}, nil
}

// Wake answers POST /api/provision/{projectId}/wake: 200 {"state":"awake"} once the
// database serves, 200 {"state":"not_asleep"} when nothing sleeps for the project,
// 202 {"state":"waking"} with Retry-After while the wake runs, 502 when it failed.
func (h *ProjectWakeHandler) Wake(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, projectParam)
	call := h.start(projectID)
	timer := time.NewTimer(h.wait)
	defer timer.Stop()
	select {
	case <-call.done:
		h.answer(w, projectID, call.err)
	case <-timer.C:
		h.answer(w, projectID, warmpool.ErrWakeWait)
	case <-r.Context().Done():
	}
}

// start joins the project's wake under way, or begins one that no caller's hang-up cuts short.
func (h *ProjectWakeHandler) start(projectID string) *projectWake {
	h.mu.Lock()
	defer h.mu.Unlock()
	if call, running := h.inflight[projectID]; running {
		return call
	}
	call := &projectWake{done: make(chan struct{})}
	h.inflight[projectID] = call
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), wakeBudget)
		defer cancel()
		_, call.err = h.waker.WakeProject(ctx, projectID)
		h.mu.Lock()
		delete(h.inflight, projectID)
		h.mu.Unlock()
		close(call.done)
	}()
	return call
}

func (h *ProjectWakeHandler) answer(w http.ResponseWriter, projectID string, err error) {
	switch {
	case err == nil:
		writeWakeState(w, http.StatusOK, wakeStateAwake)
	case errors.Is(err, storage.ErrNoWakerRoute):
		writeWakeState(w, http.StatusOK, wakeStateNotAsleep)
	case errors.Is(err, warmpool.ErrWakeWait):
		w.Header().Set(headerRetryAfter, strconv.Itoa(wakeRetryAfterSeconds))
		writeWakeState(w, http.StatusAccepted, wakeStateWaking)
	default:
		log.Printf("ERROR: project wake: %s: %v", logsafe.Value(projectID), err)
		httpError(w, "wake failed", http.StatusBadGateway)
	}
}

// wakeAnswer is the body of a wake that did not fail: where the database is, and nothing about where it runs.
type wakeAnswer struct {
	State string `json:"state"`
}

func writeWakeState(w http.ResponseWriter, status int, state string) {
	writeJSONStatus(w, status, wakeAnswer{State: state})
}
