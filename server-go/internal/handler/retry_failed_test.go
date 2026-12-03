package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
	"github.com/go-chi/chi/v5"
)

// EXC-762: POST /api/provision/{projectId}/retry builds the database of a
// failed, rolled-back project again.

const (
	rowFailed = "FAILED"
	rowActive = "ACTIVE"
)

type retryRouteFixture struct {
	router    chi.Router
	svc       *service.ProvisioningService
	store     *storage.FileSystemStore
	mock      *k8s.MockClient
	ledger    *fakestore.RetryLedger
	projectID string
	builds    []func()
	now       time.Time
}

func newRetryRouteFixture(t *testing.T, oneTimePasswords bool) *retryRouteFixture {
	t.Helper()
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	mock := k8s.NewMockClient()
	mock.WildcardPodReady = true
	mock.AutoReconcileClusters = true
	mock.Capacity = k8s.ClusterCapacity{Nodes: []k8s.NodeCapacity{{Name: "roomy", AllocatableCPUMilli: 32000, AllocatableMemBytes: 64 << 30}},
		AllocatableCPUMilli: 32000, AllocatableMemBytes: 64 << 30}
	mock.WildcardSecret = map[string][]byte{"username": []byte("app"), "password": []byte("pw-from-cluster"), "dbname": []byte("app")}
	orgs := fakestore.NewOrgs()
	orgs.AddOrg("org1", domain.Free)
	svc := service.NewProvisioningService(store, provisioner.NewFactory(provisioner.NewPostgreSQLProvisioner(mock, "")), mock)
	withBackupTarget(t, svc)
	svc.SetVault(newFakeVault())
	svc.SetOrgStore(orgs)
	creds := &domain.S3Credentials{AccessKeyID: "k", SecretAccessKey: "s", Bucket: "b"}
	svc.SetBackupPurger(service.NewBackupPurger(service.StaticBackupStorage(creds), "backups/",
		func(context.Context, *domain.S3Credentials) (service.ObjectDeleter, error) { return emptyStore{}, nil }))
	if oneTimePasswords {
		svc.SetFeatures(features.NewStatic(features.OneTimeCredentials))
	}
	f := &retryRouteFixture{svc: svc, store: store, mock: mock, ledger: fakestore.NewRetryLedger(), now: time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)}
	svc.SetFailedRetry(f.ledger, f.ledger)
	svc.SetRetryClock(func() time.Time { return f.now })
	svc.SetBackgroundRunner(func(build func()) { f.builds = append(f.builds, build) })

	mock.CRDError = errors.New("cluster rejected")
	failed, err := svc.Provision(context.Background(), domain.ProvisioningRequest{
		ProjectName: "retry-db", OrgID: "org1", OwnerID: "user-1", DBType: domain.PostgreSQL, PostgresVersion: "17"})
	mock.CRDError = nil
	if err != nil || failed.Status != rowFailed {
		t.Fatalf("setup: %+v %v", failed, err)
	}
	f.projectID = failed.ProjectID
	h := NewProvisioningHandler(svc, &adminOrgStore{})
	h.SetInstanceStore(store)
	f.router = chi.NewRouter()
	f.router.Post("/api/provision/{projectId}/retry", h.RetryFailed)
	return f
}

func (f *retryRouteFixture) post(body, prefer string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/provision/"+f.projectID+"/retry", strings.NewReader(body))
	if prefer != "" {
		req.Header.Set("Prefer", prefer)
	}
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, req.WithContext(auth.SetUser(req.Context(), &domain.User{ID: "user-1", Role: "user", Active: true})))
	return w
}

func TestRetryFailedBuildsAndShowsTheOwnerPasswordOnce(t *testing.T) {
	f := newRetryRouteFixture(t, true)

	w := f.post("", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	var got struct {
		ProjectID  string `json:"projectId"`
		Status     string `json:"status"`
		NoDatabase bool   `json:"noDatabase"`
		Password   string `json:"password"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.ProjectID != f.projectID || got.Status != rowActive || got.NoDatabase || len(got.Password) < 16 {
		t.Fatalf("answer %+v, want the built project and a new password shown once", got)
	}
	if strings.Contains(w.Body.String(), "org1-"+f.projectID) {
		t.Fatalf("the answer names the namespace: %s", w.Body.String())
	}
}

func TestRetryFailedDoesNotMintAPasswordWhenOneTimeCredentialsAreOff(t *testing.T) {
	f := newRetryRouteFixture(t, false)
	w := f.post("", "")
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), `"password"`) {
		t.Fatalf("got %d %s, want a built project and no password", w.Code, w.Body.String())
	}
}

func TestRetryFailedPreferRespondAsyncAnswers202WhileTheDatabaseIsBuilt(t *testing.T) {
	f := newRetryRouteFixture(t, true)

	w := f.post("{}", "respond-async")
	if w.Code != http.StatusAccepted {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	var got struct {
		Status   string `json:"status"`
		Password string `json:"password"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Status != string(domain.StatusProvisioning) || got.Password == "" {
		t.Fatalf("answer %+v, want PROVISIONING and the password shown once", got)
	}
	if len(f.builds) != 1 {
		t.Fatalf("builds started %d, want 1", len(f.builds))
	}
	f.builds[0]()
	if row, _ := f.store.FindByProjectID(f.projectID); row.Status != rowActive || row.NoDatabase {
		t.Fatalf("after the build: %+v", row)
	}
}

// The recorded choices are the request: nothing a caller sends widens them.
func TestRetryFailedTakesNoSettings(t *testing.T) {
	for _, body := range []string{`{"tier":"STANDARD"}`, `{"postgresVersion":"16"}`, `[]`, `not json`, `{"databaseType":"POSTGRESQL"}`} {
		f := newRetryRouteFixture(t, true)
		w := f.post(body, "")
		if w.Code != http.StatusBadRequest {
			t.Fatalf("body %q: got %d %s, want 400", body, w.Code, w.Body.String())
		}
		if row, _ := f.store.FindByProjectID(f.projectID); row.Status != rowFailed {
			t.Fatalf("body %q moved the project", body)
		}
	}
}

func TestRetryFailedAnswersEachRefusalPlainly(t *testing.T) {
	cases := map[string]struct {
		stage func(*retryRouteFixture)
		want  int
		says  string
	}{
		"cleanup still finishing": {func(f *retryRouteFixture) { f.mock.Namespaces["org1-"+f.projectID] = true }, http.StatusConflict, "cleanup of the failed attempt is still finishing"},
		"not failed": {func(f *retryRouteFixture) {
			row, _ := f.store.FindByProjectID(f.projectID)
			row.Status, row.CurrentStage = rowActive, domain.StageCompleted
			_ = f.store.Update(row)
		}, http.StatusConflict, "only a failed project can be retried"},
		"a rollback not proven": {func(f *retryRouteFixture) {
			row, _ := f.store.FindByProjectID(f.projectID)
			row.RollbackLog = ""
			_ = f.store.Update(row)
		}, http.StatusConflict, "cannot be retried automatically"},
		"too many attempts": {func(f *retryRouteFixture) {
			for i := 0; i < 3; i++ {
				_ = f.ledger.RecordRetryAttempt(context.Background(), f.projectID, f.now.Add(-time.Duration(10+i)*time.Minute))
			}
		}, http.StatusTooManyRequests, "try again after"},
		"backups cannot be cleared": {func(f *retryRouteFixture) { f.svc.SetBackupPurger(nil) }, http.StatusConflict, "backups could not be cleared yet"},
		"another deployment mode": {func(f *retryRouteFixture) {
			row, _ := f.store.FindByProjectID(f.projectID)
			row.DeploymentMode = domain.ModeDocker
			_ = f.store.Update(row)
		}, http.StatusConflict, "created in another deployment mode than this install runs"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newRetryRouteFixture(t, true)
			tc.stage(f)
			w := f.post("", "")
			if w.Code != tc.want || !strings.Contains(w.Body.String(), tc.says) {
				t.Fatalf("got %d %s, want %d containing %q", w.Code, w.Body.String(), tc.want, tc.says)
			}
			for _, internal := range []string{"org1-" + f.projectID, "namespace", "cluster rejected", "api server"} {
				if strings.Contains(w.Body.String(), internal) {
					t.Fatalf("the refusal names %q: %s", internal, w.Body.String())
				}
			}
		})
	}
}

func TestRetryFailedTellsWhenToComeBack(t *testing.T) {
	f := newRetryRouteFixture(t, true)
	for i := 0; i < 3; i++ {
		_ = f.ledger.RecordRetryAttempt(context.Background(), f.projectID, f.now.Add(-time.Duration(10+i)*time.Minute))
	}
	w := f.post("", "")
	// The clock is the service's: Retry-After is read against it.
	wait, err := strconv.Atoi(w.Header().Get("Retry-After"))
	if w.Code != http.StatusTooManyRequests || err != nil || wait < 1 || wait > 3600 {
		t.Fatalf("got %d, Retry-After %q (%v), want 429 and the seconds to wait", w.Code, w.Header().Get("Retry-After"), err)
	}
}

// What went wrong inside is for the log, never for the caller.
func TestRetryFailedHidesAnInternalFailure(t *testing.T) {
	f := newRetryRouteFixture(t, true)
	f.mock.NamespaceExistsError = errors.New("dial tcp 10.0.0.7:6443: connect: connection refused")
	w := f.post("", "")
	if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "10.0.0.7") || strings.Contains(w.Body.String(), "dial") {
		t.Fatalf("got %d %s, want a plain 500", w.Code, w.Body.String())
	}
}

func TestRetryFailedAnswersTheRefusalsOfEveryKind(t *testing.T) {
	cases := map[string]struct {
		stage func(*retryRouteFixture)
		want  int
	}{
		"an install that cannot keep the attempts": {func(f *retryRouteFixture) { f.svc.SetFailedRetry(nil, nil) }, http.StatusServiceUnavailable},
		"settings the platform does not run": {func(f *retryRouteFixture) {
			row, _ := f.store.FindByProjectID(f.projectID)
			row.PostgresVersion = "9"
			_ = f.store.Update(row)
		}, http.StatusBadRequest},
		"DocumentDB where it is not installed": {func(f *retryRouteFixture) {
			row, _ := f.store.FindByProjectID(f.projectID)
			row.DocumentDB = true
			_ = f.store.Update(row)
		}, http.StatusConflict},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newRetryRouteFixture(t, true)
			tc.stage(f)
			if w := f.post("", ""); w.Code != tc.want {
				t.Fatalf("got %d %s, want %d", w.Code, w.Body.String(), tc.want)
			}
		})
	}
}

func TestRetryFailedNeedsASignedInCaller(t *testing.T) {
	f := newRetryRouteFixture(t, true)
	req := httptest.NewRequest(http.MethodPost, "/api/provision/"+f.projectID+"/retry", strings.NewReader(""))
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("got %d, want 401", w.Code)
	}
}

func TestRetryFailedAsyncRefusalIsAnswered(t *testing.T) {
	f := newRetryRouteFixture(t, true)
	f.mock.Namespaces["org1-"+f.projectID] = true
	if w := f.post("", "respond-async"); w.Code != http.StatusConflict || len(f.builds) != 0 {
		t.Fatalf("got %d, builds %d, want 409 and none started", w.Code, len(f.builds))
	}
}

// A project deleted between the access check and the retry is gone, not broken.
func TestRetryFailedAnswers404ForAProjectThatVanished(t *testing.T) {
	for _, gone := range []error{service.ErrProjectNotFound, storage.ErrProjectNotFound} {
		w := httptest.NewRecorder()
		writeRetryError(w, "proj-1", gone)
		if w.Code != http.StatusNotFound {
			t.Fatalf("%v: got %d, want 404", gone, w.Code)
		}
	}
}

// A build that fails leaves no database, so the password minted for it is not shown.
func TestRetryFailedShowsNoPasswordWhenTheBuildFails(t *testing.T) {
	f := newRetryRouteFixture(t, true)
	f.mock.CRDError = errors.New("cluster rejected")

	w := f.post("", "")
	if strings.Contains(w.Body.String(), `"password"`) {
		t.Fatalf("a failed build showed a password: %d %s", w.Code, w.Body.String())
	}
	if row, _ := f.store.FindByProjectID(f.projectID); !row.NoDatabase {
		t.Fatalf("the build did not fail as the test needs: %+v", row)
	}
}
