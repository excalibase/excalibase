package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	namedProject   = "proj-ab12cd34"
	namedNamespace = "acme-proj-ab12cd34"
)

// oneBackupAdapter knows one backup: a restore of any other id is refused.
type oneBackupAdapter struct {
	windowedAdapter
	id string
}

func (a oneBackupAdapter) CheckRestoreTarget(_ context.Context, _ *domain.DatabaseInstance, req domain.RestoreRequest) error {
	if req.BackupID != a.id {
		return &service.RestoreTargetError{Message: "not a backup of this project"}
	}
	return nil
}

// manualMySQLBackupID is the id a manual MySQL backup on Kubernetes is listed by.
func manualMySQLBackupID(t *testing.T) string {
	t.Helper()
	container := map[string]interface{}{"name": "backup", "image": "moco-backup:test", "args": []interface{}{"--endpoint=https://store.example.test"}}
	cronJob := &unstructured.Unstructured{Object: map[string]interface{}{"spec": map[string]interface{}{
		"jobTemplate": map[string]interface{}{"spec": map[string]interface{}{"template": map[string]interface{}{
			"metadata": map[string]interface{}{"labels": map[string]interface{}{"app.kubernetes.io/instance": "proj-ab12cd34-mysql"}},
			"spec":     map[string]interface{}{"containers": []interface{}{container}},
		}}},
	}}}
	cronJob.SetName(k8s.MySQLBackupCronJobName(domain.NewInfraNames(namedProject)))
	cronJob.SetNamespace(namedNamespace)
	job, err := k8s.BuildManualMySQLBackupJob(cronJob, time.Date(2026, 12, 24, 10, 10, 10, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	return job.GetName()
}

func namedBackupRouter(t *testing.T, mode domain.DeploymentMode, engine domain.DatabaseType, backupID, reason string) *chi.Mux {
	t.Helper()
	dir := t.TempDir()
	store, _ := storage.NewFileSystemStore(dir)
	backupSvc := service.NewBackupService(store, holdsBackup(t, &domain.DatabaseInstance{Namespace: namedNamespace, Infra: domain.NewInfraNames(namedProject)}, backupID), dir, testBackupStorage())
	backupSvc.SetOrgProjectCapacity(unlimitedCapacity{})
	backupSvc.RegisterEngineAdapter(mode, engine, oneBackupAdapter{id: backupID})
	enabled := true
	if err := store.Create(&domain.DatabaseInstance{
		ProjectID: namedProject, OrgID: "o", Namespace: namedNamespace, Infra: domain.NewInfraNames(namedProject),
		DBType: engine, DeploymentMode: mode, Status: "ACTIVE", BackupEnabled: &enabled,
	}); err != nil {
		t.Fatal(err)
	}
	jobs := &fakeRestoreJobStoreForHandler{jobs: map[string]domain.RestoreJob{
		"failed": {ID: "failed", SourceProjectID: namedProject, NewProjectID: namedProject, Status: domain.RestoreStatusFailed, FailureReason: reason},
	}}
	orch := service.NewRestoreOrchestrator(service.RestoreOrchestratorConfig{Jobs: jobs, Slots: unmeteredSlots{}})
	orch.SetSteps([]service.RestoreStep{{Name: "noop", Run: func(context.Context, *domain.RestoreJob) error { return nil }}})
	h := NewBackupHandler(backupSvc)
	h.SetRestoreOrchestrator(orch)
	router := chi.NewRouter()
	router.Route("/api/provision/{projectId}/backup", func(r chi.Router) { h.Routes(r) })
	return router
}

// EXC-1280: the backup a failed restore tells its owner to use is named as the
// restore route takes it; the cluster's own names stay out of the sentence.
func TestABackupNamedInAFailedRestoreCanBeRestored(t *testing.T) {
	names := domain.NewInfraNames(namedProject)
	cases := []struct {
		name   string
		mode   domain.DeploymentMode
		engine domain.DatabaseType
		id     string
	}{
		{"postgres on kubernetes, manual", domain.ModeK8s, domain.PostgreSQL, names.BackupPrefix + "-backup-20261224-101010"},
		{"postgres on kubernetes, scheduled", domain.ModeK8s, domain.PostgreSQL, names.ScheduledBackup() + "-20261224101010"},
		{"postgres on one host", domain.ModeDocker, domain.PostgreSQL, "backup-20261224-101010.123"},
		{"mysql on kubernetes, manual", domain.ModeK8s, domain.MySQL, manualMySQLBackupID(t)},
		{"mysql on kubernetes, scheduled", domain.ModeK8s, domain.MySQL, "20261224-101010"},
		{"mysql on one host", domain.ModeDocker, domain.MySQL, "20261224-101010"},
	}
	named := regexp.MustCompile(`restore backup (\S+) into`)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			reason := "dial " + names.PostgresService("rw") + "." + namedNamespace + ".svc:5432 in " + namedNamespace +
				": restore backup " + c.id + " into this project"
			router := namedBackupRouter(t, c.mode, c.engine, c.id, reason)

			answer := httptest.NewRecorder()
			router.ServeHTTP(answer, httptest.NewRequest(http.MethodGet, "/api/provision/"+namedProject+"/backup/restore/failed", nil))
			var job domain.RestoreJob
			if err := json.Unmarshal(answer.Body.Bytes(), &job); err != nil || answer.Code != http.StatusOK {
				t.Fatalf("job: %d %s %v", answer.Code, answer.Body.String(), err)
			}
			if strings.Contains(job.FailureReason, namedNamespace) || strings.Contains(job.FailureReason, ".svc") {
				t.Errorf("the answer names the cluster: %s", job.FailureReason)
			}
			match := named.FindStringSubmatch(job.FailureReason)
			if match == nil {
				t.Fatalf("no backup is named: %s", job.FailureReason)
			}

			request := httptest.NewRequest(http.MethodPost, "/api/provision/"+namedProject+"/backup/restore",
				strings.NewReader(`{"newProjectName":"copy","backupId":"`+match[1]+`"}`))
			request.Header.Set("Content-Type", "application/json")
			restored := httptest.NewRecorder()
			router.ServeHTTP(restored, request)
			if restored.Code != http.StatusOK {
				t.Errorf("restore of %q: %d %s", match[1], restored.Code, restored.Body.String())
			}
		})
	}
}
