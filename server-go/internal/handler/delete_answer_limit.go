package handler

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"runtime/debug"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// answerLimit is how long a delete, pause or resume without Prefer: respond-async is waited for before it is
// answered 202. The proxies in front give up at 100 and 120 seconds, and would show their own error for work
// that goes on. Tests shorten it.
var answerLimit = 90 * time.Second

// deletionStillRunning is what such a caller reads.
const deletionStillRunning = "The deletion is still running and goes on by itself. Read the project to see how it ends."

// withinAnswerLimit runs work to its end, whatever the caller does, and reports whether it ended in time to be
// answered. What did not has its outcome on the project and in the log, where action names it.
func withinAnswerLimit(r *http.Request, action string, work func(context.Context) (*domain.DatabaseInstance, error)) (*domain.DatabaseInstance, bool, error) {
	type outcome struct {
		inst *domain.DatabaseInstance
		err  error
	}
	done := make(chan outcome, 1)
	// Work that only waits is told so in time: after the 202 nobody would hear that it was refused.
	ctx := service.WaitUntil(context.WithoutCancel(r.Context()), time.Now().Add(answerLimit*5/6))
	go func() {
		// The router's recovery does not reach a goroutine; without this a panic ends the server.
		defer func() {
			if cause := recover(); cause != nil {
				log.Printf("ERROR: action=%s panic=%v\n%s", action, cause, debug.Stack())
				done <- outcome{err: fmt.Errorf("%s panicked: %v", action, cause)}
			}
		}()
		inst, err := work(ctx)
		if err != nil {
			log.Printf("action=%s path=%s ended err=%v", action, safeLog(r.URL.Path), err)
		}
		done <- outcome{inst, err}
	}()
	limit := time.NewTimer(answerLimit)
	defer limit.Stop()
	select {
	case ended := <-done:
		return ended.inst, true, ended.err
	case <-limit.C:
		return nil, false, nil
	}
}

// answerDeletionStillRunning answers 202 with the project's status as it stands.
func (h *ProvisioningHandler) answerDeletionStillRunning(w http.ResponseWriter, projectID, shownID string, backups bool) {
	answer := map[string]interface{}{
		projectParam:        shownID,
		"deletionContinues": true,
		deleteBackupsKey:    backups,
		keyMessage:          deletionStillRunning,
	}
	if inst, err := h.svc.GetInstance(projectID); err == nil && inst != nil {
		answer[statusKey] = inst.Status
	}
	writeJSONStatus(w, http.StatusAccepted, answer)
}

// lifecycleEnded waits for a pause or resume as long as the proxies in front do, and reports whether it ended
// well. It has answered otherwise: with the refusal, or with 202 for work that goes on by itself (EXC-1652).
func (h *ProvisioningHandler) lifecycleEnded(w http.ResponseWriter, r *http.Request, projectID, action string, run func(context.Context) error) bool {
	_, ended, err := withinAnswerLimit(r, action, func(ctx context.Context) (*domain.DatabaseInstance, error) {
		return nil, run(ctx)
	})
	if ended && err == nil {
		return true
	}
	h.writeLifecycleStarted(r.Context(), w, projectID, !ended, err)
	return false
}
