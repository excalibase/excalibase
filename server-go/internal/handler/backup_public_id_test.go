package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
)

const listedManualBackup = "manual-20261224-101010"

// EXC-1070: a manual MySQL backup is named by when it was taken, and both that name and the one it was listed
// by before restore it.
func TestAManualMySQLBackupIsNamedByItsTime(t *testing.T) {
	jobName := manualMySQLBackupID(t)
	router := namedBackupRouter(t, domain.ModeK8s, domain.MySQL, jobName, "restore backup "+jobName+" into this project")

	answer := httptest.NewRecorder()
	router.ServeHTTP(answer, httptest.NewRequest(http.MethodGet, "/api/provision/"+namedProject+"/backup/restore/failed", nil))
	var job domain.RestoreJob
	if err := json.Unmarshal(answer.Body.Bytes(), &job); err != nil {
		t.Fatalf("%d %s", answer.Code, answer.Body)
	}
	if job.FailureReason != "restore backup "+listedManualBackup+" into this project" {
		t.Errorf("reason: %q", job.FailureReason)
	}

	if strings.Contains(answer.Body.String(), "moco") {
		t.Errorf("job: %s", answer.Body)
	}

	list := httptest.NewRecorder()
	router.ServeHTTP(list, httptest.NewRequest(http.MethodGet, "/api/provision/"+namedProject+"/backup/list", nil))
	if body := list.Body.String(); strings.Contains(body, "moco") || !strings.Contains(body, `"id":"`+listedManualBackup+`"`) {
		t.Errorf("list: %s", body)
	}

	for _, id := range []string{listedManualBackup, jobName} {
		request := httptest.NewRequest(http.MethodPost, "/api/provision/"+namedProject+"/backup/restore",
			strings.NewReader(`{"newProjectName":"copy","backupId":"`+id+`"}`))
		restored := httptest.NewRecorder()
		// A router each, as one restore of a project runs at a time.
		namedBackupRouter(t, domain.ModeK8s, domain.MySQL, jobName, "").ServeHTTP(restored, request)
		if restored.Code != http.StatusOK {
			t.Errorf("restore of %q: %d %s", id, restored.Code, restored.Body)
		}
	}
}

func (a oneBackupAdapter) List(context.Context, *domain.DatabaseInstance) ([]service.BackupRef, error) {
	return []service.BackupRef{{ID: a.id, ProjectID: namedProject, Status: domain.RestoreStatusCompleted, StartedAt: "2026-12-24T10:10:10Z"}}, nil
}
