package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/pkg/vault"
	"github.com/go-chi/chi/v5"
)

// A handler whose store fails with a cause full of platform words must answer the one generic
// sentence and a reference, and must log the cause under that reference (EXC-1070 B).
func assertGenericFailure(t *testing.T, what string, rec *httptest.ResponseRecorder, logs string, inLog ...string) {
	t.Helper()
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("%s: status %d, want 500 (%s)", what, rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), domain.MsgTryAgain) {
		t.Fatalf("%s: body %q does not carry the generic sentence", what, rec.Body.String())
	}
	for _, leaked := range []string{leakMarker, "prj-abc", "users_username_key", "192.168", "pq:"} {
		if strings.Contains(rec.Body.String(), leaked) {
			t.Fatalf("%s: the body carries %q: %s", what, leaked, rec.Body.String())
		}
	}
	ref := rec.Header().Get(errorRefHeader)
	if len(ref) != 8 || !strings.Contains(logs, ref) {
		t.Fatalf("%s: reference %q must be in the log: %q", what, ref, logs)
	}
	if len(inLog) == 0 {
		inLog = []string{leakMarker}
	}
	for _, cause := range inLog {
		if !strings.Contains(logs, cause) {
			t.Fatalf("%s: the log must keep the cause %q: %q", what, cause, logs)
		}
	}
}

func serveLogged(h http.Handler, method, target, body string) (*httptest.ResponseRecorder, string) {
	var rec *httptest.ResponseRecorder
	logs := captureLogs(&testing.T{}, func() {
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req)
	})
	return rec, logs
}

func TestGenericTextForEachStatusACustomerCanOnlyRetry(t *testing.T) {
	cases := map[int]string{
		http.StatusNotFound:        "Not found.",
		http.StatusForbidden:       "You do not have access to this.",
		http.StatusUnauthorized:    "Sign in again to continue.",
		http.StatusTooManyRequests: "Too many requests. Try again in a little while.",
		http.StatusBadGateway:      domain.MsgTryAgain,
	}
	for status, want := range cases {
		if got := genericText(status); got != want {
			t.Errorf("genericText(%d) = %q, want %q", status, got, want)
		}
	}
}

func TestNoErrorHasNoPublicSentence(t *testing.T) {
	if text, ok := publicText(nil); ok || text != "" {
		t.Fatalf("publicText(nil) = %q, %v", text, ok)
	}
}

// leakMarker is a word of platform machinery inside leakyCause: it must reach the log and never the answer.
const leakMarker = "stg2"

type failingParamGroups struct{ *memoryParamGroups }

var errLeaky = errors.New(leakyCause)

func (failingParamGroups) Save(*domain.ParameterGroup) error                 { return errLeaky }
func (failingParamGroups) FindByName(string) (*domain.ParameterGroup, error) { return nil, errLeaky }
func (failingParamGroups) FindAll() ([]*domain.ParameterGroup, error)        { return nil, errLeaky }
func (failingParamGroups) Delete(string) error                               { return errLeaky }

func TestParameterGroupStoreFailuresAnswerTheGenericSentence(t *testing.T) {
	h := NewParameterGroupHandler(failingParamGroups{newMemoryParamGroups()})
	r := chi.NewRouter()
	r.Route("/pg", h.Routes)
	body := `{"name":"pg1","parameters":{}}`
	for _, c := range []struct{ method, target, body string }{
		{"GET", "/pg/", ""},
		{"GET", "/pg/pg1", ""},
		{"POST", "/pg/", body},
		{"PUT", "/pg/pg1", body},
		{"DELETE", "/pg/pg1", ""},
	} {
		rec, logs := serveLogged(adminOnly(r), c.method, c.target, c.body)
		assertGenericFailure(t, c.method+" "+c.target, rec, logs)
	}
}

// adminOnly signs every request in as a platform admin, the way the routes are mounted in main.go.
func adminOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		user := &domain.User{ID: "caller", Role: "platform_admin", Active: true}
		ctx := auth.SetToken(auth.SetUser(req.Context(), user), &domain.AccessToken{})
		next.ServeHTTP(w, req.WithContext(ctx))
	})
}

type leakyTierStore struct {
	*fakeTierStore
	failList, failGet, failUpsert bool
}

func (f *leakyTierStore) ListTierConfigs(ctx context.Context) (map[domain.TierType]config.TierConfig, error) {
	if f.failList {
		return nil, errLeaky
	}
	return f.fakeTierStore.ListTierConfigs(ctx)
}

func (f *leakyTierStore) GetTierConfig(ctx context.Context, tier domain.TierType) (config.TierConfig, bool, error) {
	if f.failGet {
		return config.TierConfig{}, false, errLeaky
	}
	return f.fakeTierStore.GetTierConfig(ctx, tier)
}

func (f *leakyTierStore) UpsertTierConfig(ctx context.Context, tier domain.TierType, tc config.TierConfig, v *int) (int, error) {
	if f.failUpsert {
		return 0, errLeaky
	}
	return f.fakeTierStore.UpsertTierConfig(ctx, tier, tc, v)
}

const tierBody = `{"maxProjects":1,"instances":1,"storageSize":"5Gi","maxStorageSize":"5Gi","maxAppDiskSize":"1Gi","maxApps":2,"memory":"512Mi","cpu":"0.5"}`

func TestTierStoreFailuresAnswerTheGenericSentence(t *testing.T) {
	cases := map[string]*leakyTierStore{
		"list":   {failList: true},
		"read":   {failGet: true},
		"upsert": {failUpsert: true},
	}
	for name, store := range cases {
		store.fakeTierStore = &fakeTierStore{m: map[domain.TierType]config.TierConfig{}}
		h := NewTierHandler(store)
		var rec *httptest.ResponseRecorder
		logs := captureLogs(t, func() {
			rec = httptest.NewRecorder()
			if name == "list" {
				h.List(rec, httptest.NewRequest("GET", "/", nil))
				return
			}
			h.Update(rec, newTierReqWithParam("PUT", tierBody, string(domain.Free)))
		})
		assertGenericFailure(t, name, rec, logs)
	}
}

// failingVaultStore opens like any vault and then fails every read and write with a cause full of machinery.
type failingVaultStore struct {
	*vault.MemoryStore
	failing bool
}

func (s *failingVaultStore) GetSecret(p string) ([]byte, error) {
	if s.failing {
		return nil, errLeaky
	}
	return s.MemoryStore.GetSecret(p)
}

func (s *failingVaultStore) PutSecret(p string, d []byte) error {
	if s.failing {
		return errLeaky
	}
	return s.MemoryStore.PutSecret(p, d)
}

func (s *failingVaultStore) PutSecretIfAbsent(p string, d []byte) (bool, error) {
	if s.failing {
		return false, errLeaky
	}
	return s.MemoryStore.PutSecretIfAbsent(p, d)
}

func (s *failingVaultStore) DeleteSecret(p string) error {
	if s.failing {
		return errLeaky
	}
	return s.MemoryStore.DeleteSecret(p)
}

func (s *failingVaultStore) DeletePrefix(p string) (int, error) {
	if s.failing {
		return 0, errLeaky
	}
	return s.MemoryStore.DeletePrefix(p)
}

func (s *failingVaultStore) ListSecrets(p string) ([]string, error) {
	if s.failing {
		return nil, errLeaky
	}
	return s.MemoryStore.ListSecrets(p)
}

func failingVaultHandler(t *testing.T) *VaultHandler {
	t.Helper()
	store := &failingVaultStore{MemoryStore: vault.NewMemoryStore()}
	v, err := vault.NewWithStore(store)
	if err != nil {
		t.Fatalf("new vault: %v", err)
	}
	t.Cleanup(func() { v.Close() })
	res, err := v.Init(1, 1)
	if err != nil {
		t.Fatalf("init vault: %v", err)
	}
	if _, err := v.Unseal(res.Shares[0]); err != nil {
		t.Fatalf("unseal vault: %v", err)
	}
	store.failing = true
	return NewVaultHandler(v)
}

func TestVaultStoreFailuresAnswerTheGenericSentence(t *testing.T) {
	h := failingVaultHandler(t)
	r := chi.NewRouter()
	r.Get("/projects/{projectId}/names", h.ListProjectSecretNames)
	r.Get("/pki/public-key", h.GetPublicKey)
	r.Get("/secrets-list", h.ListSecrets)
	r.Delete("/secrets-list", h.DeletePrefix)
	r.Get("/secrets/*", h.GetSecret)
	r.Put("/secrets/*", h.PutSecret)
	r.Delete("/secrets/*", h.DeleteSecret)
	for _, c := range []struct{ method, target, body string }{
		{"GET", "/projects/proj-a/names", ""},
		{"GET", "/pki/public-key", ""},
		{"GET", "/secrets-list?prefix=misc/", ""},
		{"DELETE", "/secrets-list?prefix=misc/", ""},
		{"GET", "/secrets/misc/one", ""},
		{"PUT", "/secrets/misc/one", `{"k":"v"}`},
		{"DELETE", "/secrets/misc/one", ""},
	} {
		rec, logs := serveLogged(adminOnly(r), c.method, c.target, c.body)
		assertGenericFailure(t, c.method+" "+c.target, rec, logs)
	}
}

// A project whose database credentials cannot be read answers the generic sentence on every realtime route,
// never the vault path or the lookup error.
func TestRealtimeDialFailuresAnswerTheGenericSentence(t *testing.T) {
	r, _, _ := setupRealtimeRouter(t, nil)
	base := "/api/projects/proj-known/realtime"
	for _, c := range []struct{ method, target string }{
		{"GET", base + "/tables"},
		{"PUT", base + "/tables/public/posts"},
		{"DELETE", base + "/tables/public/posts"},
		{"POST", base + "/enable-all"},
		{"POST", base + "/disable-all"},
	} {
		rec, logs := serveLogged(r, c.method, c.target, "")
		assertGenericFailure(t, c.method+" "+c.target, rec, logs, "excalibase_app")
	}
}

type leakyJobStore struct{ *fakeRestoreJobStoreForHandler }

func (leakyJobStore) FindRestoreJob(context.Context, string, string) (*domain.RestoreJob, error) {
	return nil, errLeaky
}

type leakyDeleteSchedules struct{ failingScheduleStore }

func (leakyDeleteSchedules) DeleteSchedule(context.Context, string) error { return errLeaky }

func TestBackupFailuresAnswerTheGenericSentence(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.NewFileSystemStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	store.Create(&domain.DatabaseInstance{ProjectID: "p-my", OrgID: "o", DBType: domain.MySQL, DeploymentMode: domain.ModeK8s, Status: "ACTIVE"})
	svc := service.NewBackupService(store, k8s.NewMockClient(), dir, testBackupStorage())
	h := NewBackupHandler(svc)
	h.SetRestoreOrchestrator(service.NewRestoreOrchestrator(service.RestoreOrchestratorConfig{
		Jobs: leakyJobStore{&fakeRestoreJobStoreForHandler{}}, Slots: unmeteredSlots{},
	}))
	h.SetScheduler(service.NewBackupScheduler(service.BackupSchedulerConfig{Schedules: leakyDeleteSchedules{}}))
	r := chi.NewRouter()
	r.Route("/api/provision/{projectId}/backup", h.Routes)

	for _, c := range []struct{ method, target, inLog string }{
		{"GET", "/api/provision/p-my/backup/list", ""},
		{"GET", "/api/provision/missing/backup/wal-lag", "project not found"},
		{"GET", "/api/provision/p-my/backup/restore/job-1", leakMarker},
		{"DELETE", "/api/provision/p-my/backup/schedule", leakMarker},
	} {
		rec, logs := serveLogged(adminOnly(r), c.method, c.target, "")
		if c.inLog == "" {
			c.inLog = "ref"
		}
		assertGenericFailure(t, c.method+" "+c.target, rec, logs, c.inLog)
	}
}

type leakyEgressStore struct{}

func (leakyEgressStore) GetEgressHosts(string) ([]string, error) { return nil, errLeaky }
func (leakyEgressStore) SetEgressHosts(string, []string) error   { return errLeaky }

func TestEgressStoreFailuresAnswerTheGenericSentence(t *testing.T) {
	fx := setupEgressHandler(t)
	fx.handler.SetEgressStore(leakyEgressStore{})
	target := testFunctionsRoute + "/egress"
	for _, c := range []struct{ method, body string }{
		{"GET", ""},
		{"PUT", `{"allowedHosts":["api.example.com"]}`},
	} {
		rec, logs := serveLogged(fx.router, c.method, target, c.body)
		assertGenericFailure(t, c.method+" "+target, rec, logs)
	}
}

func TestAuditLogsOfAProjectThatCannotBeReadAnswerTheGenericSentence(t *testing.T) {
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := NewAuditHandler(service.NewAuditService(store, k8s.NewMockClient(), nil))
	r := chi.NewRouter()
	r.Get("/{projectId}/logs", h.GetLogs)
	rec, logs := serveLogged(r, "GET", "/proj-missing/logs", "")
	assertGenericFailure(t, "audit logs", rec, logs, "proj-missing")
}

// writeFails reads the sign-in policy and then cannot save it.
type writeFails struct{ *memAuthSettingsStore }

func (writeFails) SetAuthSettingsWithSignIn(context.Context, string, domain.ProjectAuthSettings, domain.ProjectAuthSignIn) error {
	return errLeaky
}

func TestAuthSettingsStoreFailuresAnswerTheGenericSentence(t *testing.T) {
	body := `{"requireEmailVerification":false,"siteUrl":"` + testAuthSiteURL + `"}`
	t.Run("read fails", func(t *testing.T) {
		fx := setupAuthSettingsHandler(t)
		fx.store.err = errLeaky
		rec, logs := serveLogged(fx.router, "PUT", testAuthPath+"/", body)
		assertGenericFailure(t, "read", rec, logs)
	})
	t.Run("save fails", func(t *testing.T) {
		fx := setupAuthSettingsHandler(t)
		fx.handler.SetAuthOAuth(AuthOAuthDeps{SignIn: writeFails{fx.store}})
		rec, logs := serveLogged(fx.router, "PUT", testAuthPath+"/", body)
		assertGenericFailure(t, "save", rec, logs)
	})
}

func TestAppStoreReadFailuresAnswerTheGenericSentence(t *testing.T) {
	r, store := setupAppRouter(t)
	store.failWith = errLeaky
	target := "/api/projects/" + appTestProject + "/apps/app-one"
	for _, method := range []string{"GET", "PATCH"} {
		req := httptest.NewRequest(method, target+"/", strings.NewReader(`{"replicas":1}`))
		req.Header.Set("If-Match", "1")
		var rec *httptest.ResponseRecorder
		logs := captureLogs(t, func() {
			rec = httptest.NewRecorder()
			r.ServeHTTP(rec, req)
		})
		assertGenericFailure(t, method, rec, logs)
	}
}

// The refusal writers answer an error they know the kind of, but not the words, with the generic sentence.
func TestKnownKindsOfAppFailureNeverCarryTheirCause(t *testing.T) {
	rollout := fmt.Errorf("%w: %v", k8s.ErrAppRollout, errLeaky)
	diskJob := fmt.Errorf("%w: %v", k8s.ErrAppDiskJob, errLeaky)
	cases := map[string]func(http.ResponseWriter){
		"canary":      func(w http.ResponseWriter) { writeCanaryError(w, "promote", rollout) },
		"deploy":      func(w http.ResponseWriter) { writeAppDeployRefusal(w, rollout) },
		"disk job":    func(w http.ResponseWriter) { writeAppDeployRefusal(w, diskJob) },
		"store error": func(w http.ResponseWriter) { (&AppHandler{}).writeStoreError(w, errLeaky) },
	}
	for name, write := range cases {
		var rec *httptest.ResponseRecorder
		logs := captureLogs(t, func() {
			rec = httptest.NewRecorder()
			write(rec)
		})
		if rec.Code != http.StatusBadGateway && rec.Code != http.StatusInternalServerError {
			t.Fatalf("%s: status %d (%s)", name, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), domain.MsgTryAgain) || strings.Contains(rec.Body.String(), leakMarker) {
			t.Fatalf("%s: body %q", name, rec.Body.String())
		}
		if ref := rec.Header().Get(errorRefHeader); len(ref) != 8 || !strings.Contains(logs, ref) || !strings.Contains(logs, leakMarker) {
			t.Fatalf("%s: reference %q and cause must be in the log: %q", name, ref, logs)
		}
	}
}

func TestInstanceListThatCannotBeReadAnswersTheGenericSentence(t *testing.T) {
	store := &inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{}, findAllErr: errLeaky}
	h := NewProvisioningHandler(service.NewProvisioningService(store, provisioner.NewFactory(), nil), &adminOrgStore{})
	rec, logs := serveLogged(adminOnly(http.HandlerFunc(h.ListInstances)), "GET", "/api/provision", "")
	assertGenericFailure(t, "list instances", rec, logs)
}

func TestAFailedKeyRotationAnswersTheGenericSentence(t *testing.T) {
	var rec *httptest.ResponseRecorder
	logs := captureLogs(t, func() {
		rec = httptest.NewRecorder()
		(&AuthHandler{}).writeRotationFailure(rec, errLeaky)
	})
	assertGenericFailure(t, "unknown", rec, logs)
}

// A rotation that stopped half way says so in its own sentence, never in the wrapping's words.
func TestAnIncompleteKeyRotationSaysSoAloneWithoutTheWrapping(t *testing.T) {
	rec := httptest.NewRecorder()
	(&AuthHandler{}).writeRotationFailure(rec, fmt.Errorf("%w: %v", errRotationIncomplete, errLeaky))
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), errRotationIncomplete.Error()) ||
		strings.Contains(rec.Body.String(), leakMarker) {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
}
