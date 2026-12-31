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

// deleteAnswerLimit is how long a DELETE without Prefer: respond-async is waited for before it is answered
// 202. The proxies in front give up at 100 and 120 seconds, and would show their own error for a delete
// that goes on. Tests shorten it.
var deleteAnswerLimit = 90 * time.Second

// deletionStillRunning is what such a caller reads.
const deletionStillRunning = "The deletion is still running and goes on by itself. Read the project to see how it ends."

// withinAnswerLimit runs a delete to its end, whatever the caller does, and reports whether it ended in
// time to be answered. One that did not has its outcome on the project and in the log.
func withinAnswerLimit(r *http.Request, work func(context.Context) (*domain.DatabaseInstance, error)) (*domain.DatabaseInstance, bool, error) {
	type outcome struct {
		inst *domain.DatabaseInstance
		err  error
	}
	done := make(chan outcome, 1)
	// A delete that only waits is told so in time: after the 202 nobody would hear that it was refused.
	ctx := service.WaitUntil(context.WithoutCancel(r.Context()), time.Now().Add(deleteAnswerLimit*5/6))
	go func() {
		// The router's recovery does not reach a goroutine; without this a panic ends the server.
		defer func() {
			if cause := recover(); cause != nil {
				log.Printf("ERROR: action=deprovision panic=%v\n%s", cause, debug.Stack())
				done <- outcome{err: fmt.Errorf("delete panicked: %v", cause)}
			}
		}()
		inst, err := work(ctx)
		if err != nil {
			log.Printf("action=deprovision path=%s ended err=%v", safeLog(r.URL.Path), err)
		}
		done <- outcome{inst, err}
	}()
	limit := time.NewTimer(deleteAnswerLimit)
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
