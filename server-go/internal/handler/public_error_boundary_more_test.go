package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
)

// With no randomness the reference is a fixed word, and the answer still carries it.
func TestAReferenceIsStillGivenWhenTheSystemHasNoRandomness(t *testing.T) {
	previous := randRead
	randRead = func([]byte) (int, error) { return 0, errors.New("no entropy") }
	t.Cleanup(func() { randRead = previous })

	if ref := errorRef(); ref != "00000000" {
		t.Fatalf("errorRef() = %q, want the fixed fallback", ref)
	}
	rec, text := answerOf(t, errLeaky, http.StatusInternalServerError)
	if text != domain.MsgTryAgain || rec.Header().Get(errorRefHeader) != "00000000" {
		t.Fatalf("answered %q with reference %q", text, rec.Header().Get(errorRefHeader))
	}
}

// signInReadsFail saves like the real store and then cannot read the sign-in policy back.
type signInReadsFail struct{ *memAuthSignInStore }

func (signInReadsFail) GetAuthSignIn(context.Context, string) (domain.ProjectAuthSignIn, error) {
	return domain.ProjectAuthSignIn{}, errLeaky
}

func TestAnAnswerBuiltAfterASavedChangeThatCannotBeReadAnswersTheGenericSentence(t *testing.T) {
	t.Run("guest captcha delete", func(t *testing.T) {
		f := setupGuestHandler(t)
		f.handler.authOAuth.SignIn = signInReadsFail{f.signIn}
		rec, logs := serveLogged(f.router, "DELETE", testGuestCaptcha, "")
		assertGenericFailure(t, "captcha delete", rec, logs)
	})
	t.Run("mfa switch off", func(t *testing.T) {
		f := setupMFAHandler(t)
		f.handler.authOAuth.SignIn = signInReadsFail{f.signIn}
		rec, logs := serveLogged(f.router, "PUT", testMFA, `{"enabled":false}`)
		assertGenericFailure(t, "mfa", rec, logs)
	})
}

type leakyHistory struct{}

func (leakyHistory) AppendMetrics(context.Context, *domain.DatabaseMetrics) error { return nil }
func (leakyHistory) GetMetricsHistory(context.Context, string, int) ([]domain.DatabaseMetrics, error) {
	return nil, errLeaky
}
func (leakyHistory) PruneMetricsBefore(context.Context, time.Time) error { return nil }

func TestMetricsHistoryThatCannotBeReadAnswersTheGenericSentence(t *testing.T) {
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	svc := service.NewMetricsService(store, k8s.NewMockClient(), t.TempDir())
	svc.SetHistory(leakyHistory{}, nil)
	r := chi.NewRouter()
	r.Route("/api/projects/{projectId}/metrics", NewMetricsHandler(svc).Routes)
	rec, logs := serveLogged(r, "GET", "/api/projects/p1/metrics/history", "")
	assertGenericFailure(t, "history", rec, logs)
}

// A MySQL project whose cluster cannot be pinned to the newer image answers the generic sentence.
func TestAMySQLMinorUpgradeThatFailsAnswersTheGenericSentence(t *testing.T) {
	store, _ := storage.NewFileSystemStore(t.TempDir())
	mock := k8s.NewMockClient()
	svc := service.NewProvisioningService(store, provisioner.NewFactory(provisioner.NewMySQLProvisioner(mock)), mock)
	svc.SetBackgroundRunner(func(func()) {})
	h := NewProvisioningHandler(svc, nil)
	h.SetInstanceStore(store)
	r := chi.NewRouter()
	r.Route("/api/provision", func(r chi.Router) { h.Routes(r) })
	// No cluster exists in the cluster API, so pinning the image fails.
	inst := &domain.DatabaseInstance{ProjectID: "my-2", OrgID: "o", Status: "ACTIVE", DBType: domain.MySQL,
		DeploymentMode: domain.ModeK8s, Tier: domain.Free, Namespace: "o-my-2", MySQLVersion: "8.4.9"}
	if err := store.Create(inst); err != nil {
		t.Fatal(err)
	}
	var rec *httptest.ResponseRecorder
	logs := captureLogs(t, func() { rec = postUpgrade(t, r, "my-2") })
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status %d (%s)", rec.Code, rec.Body.String())
	}
	assertGenericFailure(t, "mysql minor upgrade", rec, logs, "ref")
}

// A restore the platform cannot carry out answers the generic sentence, whichever step failed.
func TestRestoreFailuresAnswerTheGenericSentence(t *testing.T) {
	t.Run("restore into a new project", func(t *testing.T) {
		dir := t.TempDir()
		store, _ := storage.NewFileSystemStore(dir)
		on := true
		source := &domain.DatabaseInstance{ProjectID: "p1", Infra: domain.NewInfraNames("p1"), OrgID: "o", DeploymentMode: domain.ModeK8s, Status: "ACTIVE", BackupEnabled: &on}
		svc := service.NewBackupService(store, holdsBackup(t, source, "b1"), dir, testBackupStorage())
		svc.SetBackupCredentials(testBackupCredentials(t))
		svc.SetOrgProjectCapacity(unlimitedCapacity{})
		store.Create(source)
		r := chi.NewRouter()
		r.Route("/api/provision/{projectId}/backup", NewBackupHandler(svc).Routes)
		// The service has no project registrar wired, so creating the copy fails inside it.
		rec, logs := serveLogged(r, "POST", "/api/provision/p1/backup/restore", `{"newProjectName":"dst","backupId":"b1"}`)
		assertGenericFailure(t, "restore", rec, logs, "registrar")
	})
	t.Run("target check", func(t *testing.T) {
		var rec *httptest.ResponseRecorder
		logs := captureLogs(t, func() {
			rec = httptest.NewRecorder()
			writeRestoreTargetError(rec, errLeaky)
		})
		assertGenericFailure(t, "target", rec, logs)
	})
	t.Run("capacity check", func(t *testing.T) {
		var rec *httptest.ResponseRecorder
		logs := captureLogs(t, func() {
			rec = httptest.NewRecorder()
			(&BackupHandler{}).writeRestoreCapacityError(rec, &domain.DatabaseInstance{}, errLeaky)
		})
		assertGenericFailure(t, "capacity", rec, logs)
	})
}
