package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// namingAdapter lists the backups it is given, and names the asked one when it refuses it.
type namingAdapter struct {
	windowedAdapter
	refs []service.BackupRef
}

func (a namingAdapter) List(context.Context, *domain.DatabaseInstance) ([]service.BackupRef, error) {
	return a.refs, nil
}

func (a namingAdapter) CheckRestoreTarget(_ context.Context, _ *domain.DatabaseInstance, req domain.RestoreRequest) error {
	if req.BackupID == "" {
		return nil
	}
	for _, ref := range a.refs {
		if ref.ID == req.BackupID {
			return nil
		}
	}
	return &service.RestoreTargetError{Message: "backup " + req.BackupID + " is not one of this project's completed backups"}
}

func namingRouter(t *testing.T, refs ...service.BackupRef) *chi.Mux {
	t.Helper()
	dir := t.TempDir()
	store, _ := storage.NewFileSystemStore(dir)
	backupSvc := service.NewBackupService(store, holdsBackup(t, &domain.DatabaseInstance{Namespace: namedNamespace, Infra: domain.NewInfraNames(namedProject)}, "held"), dir, testBackupStorage())
	backupSvc.SetOrgProjectCapacity(roomyPlan{})
	backupSvc.RegisterEngineAdapter(domain.ModeK8s, domain.MySQL, namingAdapter{refs: refs})
	enabled := true
	if err := store.Create(&domain.DatabaseInstance{
		ProjectID: namedProject, OrgID: "o", Namespace: namedNamespace, Infra: domain.NewInfraNames(namedProject),
		DBType: domain.MySQL, DeploymentMode: domain.ModeK8s, Status: "ACTIVE", BackupEnabled: &enabled,
	}); err != nil {
		t.Fatal(err)
	}
	orch := service.NewRestoreOrchestrator(service.RestoreOrchestratorConfig{Jobs: &fakeRestoreJobStoreForHandler{}, Slots: unmeteredSlots{}})
	orch.SetSteps([]service.RestoreStep{{Name: "noop", Run: func(context.Context, *domain.RestoreJob) error { return nil }}})
	h := NewBackupHandler(backupSvc)
	h.SetRestoreOrchestrator(orch)
	router := chi.NewRouter()
	router.Route("/api/provision/{projectId}/backup", func(r chi.Router) {
		h.Routes(r)
		r.Post("/copy", h.Copy)
	})
	return router
}

func askBackup(router http.Handler, method, path, body string) (int, string) {
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(method, "/api/provision/"+namedProject+"/backup/"+path, strings.NewReader(body)))
	return rec.Code, rec.Body.String()
}

// EXC-1070: the answer to a copy names the backup as the list does.
func TestACopyNamesItsBackupByItsTime(t *testing.T) {
	router := namingRouter(t, service.BackupRef{ID: manualMySQLBackupID(t), ProjectID: namedProject, Status: domain.RestoreStatusCompleted, StartedAt: "2026-12-24T10:10:10Z"})
	code, body := askBackup(router, http.MethodPost, "copy", `{"name":"c","point":"latest"}`)
	if code != http.StatusOK || strings.Contains(body, "moco") || !strings.Contains(body, `"targetValue":"`+listedManualBackup+`"`) {
		t.Errorf("copy: %d %s", code, body)
	}
}

// EXC-1070: a scheduled run that is running or failed is named by its number, and that name still names it.
func TestAScheduledRunIsListedWithoutTheClustersName(t *testing.T) {
	cron := k8s.MySQLBackupCronJobName(domain.NewInfraNames(namedProject))
	refs := []service.BackupRef{
		{ID: cron + "-100001", ProjectID: namedProject, Status: "IN_PROGRESS"},
		{ID: cron + "-100002", ProjectID: namedProject, Status: "FAILED"},
	}
	code, body := askBackup(namingRouter(t, refs...), http.MethodGet, "list", "")
	for _, want := range []string{`"id":"scheduled-100001"`, `"id":"scheduled-100002"`} {
		if !strings.Contains(body, want) {
			t.Errorf("list: want %s in %d %s", want, code, body)
		}
	}
	if strings.Contains(body, "moco") {
		t.Errorf("list: %s", body)
	}
	for _, id := range []string{"scheduled-100001", cron + "-100001"} {
		if code, body := askBackup(namingRouter(t, refs...), http.MethodPost, "restore", `{"newProjectName":"copy","backupId":"`+id+`"}`); code != http.StatusOK {
			t.Errorf("restore of %q: %d %s", id, code, body)
		}
	}
}

// EXC-1070: a refusal that names the backup asked for does not turn it back into the cluster's name.
func TestARefusedBackupIsNamedAsItWasAsked(t *testing.T) {
	for _, id := range []string{"manual-20261201-000000", "scheduled-100009"} {
		code, body := askBackup(namingRouter(t), http.MethodPost, "restore", `{"newProjectName":"copy","backupId":"`+id+`"}`)
		if code != http.StatusBadRequest || strings.Contains(body, "moco") || !strings.Contains(body, "backup "+id+" is not") {
			t.Errorf("%d %s", code, body)
		}
	}
}

// A name cut in half no longer reads as one, so it is replaced before the text is cut.
func TestABackupNameIsReplacedBeforeTheTextIsCut(t *testing.T) {
	got := safeError(errors.New(strings.Repeat("x", 170) + " " + manualMySQLBackupID(t)))
	if strings.Contains(got, "moco") || !strings.Contains(got, listedManualBackup) {
		t.Errorf("got %q", got)
	}
}

// Our own sentences reach a customer by more than one answer; each names the backup the same way.
func TestOurSentencesNameABackupByItsTime(t *testing.T) {
	got := publicFailureMessage(fmt.Sprintf(service.RestoreHeldFormat, manualMySQLBackupID(t)))
	if want := fmt.Sprintf(service.RestoreHeldFormat, listedManualBackup); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
