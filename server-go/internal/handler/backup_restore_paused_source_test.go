package handler

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1288: a project that cannot be resumed is told to restore into a new project, so that restore is
// accepted while it is paused. A replace of it is not: it takes a running or stopped-restore project.
func TestAPausedProjectCanBeRestoredIntoANewProject(t *testing.T) {
	source := backedUpProject()
	source.DeploymentMode, source.Status = domain.ModeDocker, string(domain.StatusPaused)
	source.FailureReason = domain.ErrDatabaseDataGone.Error()
	h := newRestoreModesHarness(t, source)
	h.svc.SetOrgProjectCapacity(roomyPlan{})

	w, body := h.post(`{"newProjectName":"copy","targetTime":"2026-10-07T12:00:00Z"}`)
	if w.Code != 200 || body["status"] != domain.RestoreStatusRunning {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
}
