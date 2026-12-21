package handler

import (
	"errors"
	"fmt"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
	"github.com/go-chi/chi/v5"
)

const (
	chosenPassword = "correct horse battery staple"
	oneTimeBodyFmt = `{"projectName":"fresh","orgId":"org1","databaseType":"POSTGRESQL","postgresVersion":"17"%s}`
	passwordMember = `,"password":"` + chosenPassword + `"`
)

func oneTimeProvisionRouter(t *testing.T) chi.Router {
	t.Helper()
	mock := k8s.NewMockClient()
	mock.WildcardPodReady = true
	orgs := fakestore.NewOrgs()
	orgs.AddOrg("org1", domain.Free)
	store := &inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{}}
	svc := service.NewProvisioningService(store, provisioner.NewFactory(provisioner.NewPostgreSQLProvisioner(mock, "")), mock)
	withBackupTarget(t, svc)
	svc.SetOrgStore(orgs)
	svc.SetBackgroundRunner(func(func()) {})
	h := NewProvisioningHandler(svc, &owningOrgStore{})
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			next.ServeHTTP(w, req.WithContext(auth.SetUser(req.Context(), &domain.User{ID: "test-admin", Role: "platform_admin", Active: true})))
		})
	})
	r.Post(testProvisionPath, h.Provision)
	return r
}

func createdBody(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	if w.Code != http.StatusAccepted && w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return out
}

func TestCreateReturnsAGeneratedPasswordOnce(t *testing.T) {
	r := oneTimeProvisionRouter(t)
	body := createdBody(t, postProvision(r, strings.Replace(oneTimeBodyFmt, "%s", "", 1), "respond-async"))
	password, _ := body["password"].(string)
	if len(password) < 16 {
		t.Fatalf("create returned password %q, want a generated one", password)
	}
}

func TestCreateReturnsTheChosenPasswordAndRefusesAWeakOne(t *testing.T) {
	r := oneTimeProvisionRouter(t)
	body := createdBody(t, postProvision(r, strings.Replace(oneTimeBodyFmt, "%s", passwordMember, 1), "respond-async"))
	if body["password"] != chosenPassword {
		t.Errorf("create returned %v, want the chosen password", body["password"])
	}
	weak := postProvision(r, strings.Replace(oneTimeBodyFmt, "%s", `,"password":"short"`, 1), "respond-async")
	if weak.Code != http.StatusBadRequest || strings.Contains(weak.Body.String(), "short\"") && strings.Contains(weak.Body.String(), `"password"`) {
		t.Errorf("weak password: %d %s, want 400 that does not echo it", weak.Code, weak.Body.String())
	}
}

type acceptingVerifier struct{}

func (acceptingVerifier) VerifyRole(context.Context, *domain.DatabaseInstance, string, string, string) error {
	return nil
}

const oneTimeRotProject = "rot-proj"

func rotateRouter(t *testing.T, audit *recordingAudit) (chi.Router, *fakeVault) {
	return rotateRouterSeeded(t, audit, nil)
}

// rotateRouterSeeded is the rotation router after seed has added to the project's store and vault.
func rotateRouterSeeded(t *testing.T, audit *recordingAudit, seed func(*inMemoryInstanceStore, *fakeVault)) (chi.Router, *fakeVault) {
	return rotateRouterWithKube(t, audit, seed, nil)
}

// rotateRouterWithKube is rotateRouterSeeded after tune has shaped the fake cluster.
func rotateRouterWithKube(t *testing.T, audit *recordingAudit, seed func(*inMemoryInstanceStore, *fakeVault), tune func(*k8s.MockClient)) (chi.Router, *fakeVault) {
	t.Helper()
	mock := k8s.NewMockClient()
	if tune != nil {
		defer tune(mock)
	}
	mock.ExecOutput["org1-rot-proj/rot-proj-postgres-1"] = "ALTER ROLE"
	mock.Secrets["org1-rot-proj/rot-proj-postgres-app"] = map[string][]byte{"username": []byte("owner"), "password": []byte("generated-at-create")}
	mock.CRDs["org1-rot-proj/rot-proj-postgres"] = &unstructured.Unstructured{Object: map[string]any{
		"status": map[string]any{"currentPrimary": "rot-proj-postgres-1"},
	}}
	port := 5432
	store := &inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{oneTimeRotProject: {
		ProjectID: oneTimeRotProject, Infra: domain.NewInfraNames(oneTimeRotProject), OrgID: "org1", Namespace: "org1-rot-proj", DBType: domain.PostgreSQL, Status: "ACTIVE",
		Host: "h.local", Port: &port, DatabaseName: "app", Username: "owner", SSLMode: "require",
	}}}
	vault := newFakeVault()
	vault.data["projects/rot-proj/credentials/admin"] = map[string]string{"username": "owner", "password": "the-old-owner-password"}
	if seed != nil {
		seed(store, vault)
	}
	svc := service.NewProvisioningService(store, provisioner.NewFactory(provisioner.NewPostgreSQLProvisioner(mock, "")), mock)
	svc.SetVault(vault)
	svc.SetCredentialVerifier(acceptingVerifier{})
	h := NewProvisioningHandler(svc, nil)
	if audit != nil {
		h.SetAuditLog(audit)
	}
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			next.ServeHTTP(w, req.WithContext(auth.SetUser(req.Context(), &domain.User{ID: "an-admin", Role: "platform_admin", Active: true})))
		})
	})
	r.Get("/api/provision/{projectId}/credentials", h.GetCredentials)
	r.Post("/api/provision/{projectId}/credentials/rotate", h.RotateCredentials)
	return r, vault
}

func rotatePost(r chi.Router, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/provision/"+oneTimeRotProject+"/credentials/rotate", strings.NewReader(body))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestRotateShowsTheNewPasswordOnceAndTheCredentialsRouteNever(t *testing.T) {
	audit := &recordingAudit{}
	r, vault := rotateRouter(t, audit)
	w := rotatePost(r, "")
	if w.Code != http.StatusOK {
		t.Fatalf("rotate %d: %s", w.Code, w.Body.String())
	}
	var rotated map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &rotated)
	password, _ := rotated["password"].(string)
	if password == "" || password != vault.data["projects/rot-proj/credentials/admin"]["password"] {
		t.Fatalf("rotate answered %v, the vault holds %v", rotated["password"], vault.data["projects/rot-proj/credentials/admin"]["password"])
	}
	read := httptest.NewRecorder()
	r.ServeHTTP(read, httptest.NewRequest(http.MethodGet, "/api/provision/"+oneTimeRotProject+"/credentials", nil))
	if strings.Contains(read.Body.String(), password) || strings.Contains(read.Body.String(), `"password"`) {
		t.Errorf("the credentials route returned the password: %s", read.Body.String())
	}
	if len(audit.entries) != 1 || audit.entries[0].Action != auditDBPasswordReset || strings.Contains(audit.entries[0].Details, password) {
		t.Errorf("audit %+v, want one reset entry without the password", audit.entries)
	}
}

// EXC-1090: a project with a filed read-only login is shown its new password too, once, never cached,
// never in the audit row, and never again from the credentials route.
func TestRotateShowsTheReaderPasswordOnceUncachedAndUnaudited(t *testing.T) {
	audit := &recordingAudit{}
	r, vault := rotateRouterSeeded(t, audit, func(_ *inMemoryInstanceStore, v *fakeVault) {
		v.data["projects/rot-proj/credentials/excalibase_reader"] = map[string]string{"username": "excalibase_reader", "password": "the-old-reader-password"}
	})
	w := rotatePost(r, "")
	if w.Code != http.StatusOK {
		t.Fatalf("rotate %d: %s", w.Code, w.Body.String())
	}
	var rotated map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &rotated)
	filed := vault.data["projects/rot-proj/credentials/excalibase_reader"]["password"]
	if filed == "" || filed == "the-old-reader-password" || rotated["readerPassword"] != filed || rotated["readerUsername"] != "excalibase_reader" {
		t.Errorf("rotate answered reader %v/%v, the vault holds %q", rotated["readerUsername"], rotated["readerPassword"], filed)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	read := httptest.NewRecorder()
	r.ServeHTTP(read, httptest.NewRequest(http.MethodGet, "/api/provision/"+oneTimeRotProject+"/credentials", nil))
	if strings.Contains(read.Body.String(), filed) || strings.Contains(read.Body.String(), "readerPassword") {
		t.Errorf("the credentials route returned the reader password: %s", read.Body.String())
	}
	if len(audit.entries) != 1 || strings.Contains(audit.entries[0].Details, filed) {
		t.Errorf("audit %+v, want one reset entry without the reader password", audit.entries)
	}
}

func TestRotateToAChosenPasswordAndRefusesAWeakOne(t *testing.T) {
	r, vault := rotateRouter(t, nil)
	if w := rotatePost(r, `{"password":"`+chosenPassword+`"}`); w.Code != http.StatusOK ||
		vault.data["projects/rot-proj/credentials/admin"]["password"] != chosenPassword || !strings.Contains(w.Body.String(), chosenPassword) {
		t.Fatalf("chosen: %d %s", w.Code, w.Body.String())
	}
	weak := rotatePost(r, `{"password":"short"}`)
	if weak.Code != http.StatusBadRequest || strings.Contains(weak.Body.String(), "short\"") {
		t.Errorf("weak: %d %s, want 400 that does not echo it", weak.Code, weak.Body.String())
	}
}

func TestResetAnswers400ForAnUnreadableBodyAnd409ForAnUnfinishedReset(t *testing.T) {
	r, vault := rotateRouter(t, nil)
	if w := rotatePost(r, `{"password":`); w.Code != http.StatusBadRequest {
		t.Errorf("unreadable body: %d", w.Code)
	}
	vault.data["projects/rot-proj/credentials/pending/admin"] = map[string]string{"password": "left-by-an-interrupted-reset", "username": "owner"}
	w := rotatePost(r, `{"password":"`+chosenPassword+`"}`)
	if w.Code != http.StatusConflict || strings.Contains(w.Body.String(), chosenPassword) {
		t.Errorf("unfinished reset: %d %s", w.Code, w.Body.String())
	}
}

func TestCreateRefusesAChosenPasswordWithNoDatabase(t *testing.T) {
	noDatabase := `{"projectName":"fresh","orgId":"org1","noDatabase":true` + passwordMember + `}`
	if w := postProvision(oneTimeProvisionRouter(t), noDatabase, "respond-async"); w.Code != http.StatusBadRequest {
		t.Errorf("no database: %d %s", w.Code, w.Body.String())
	}
}

// owningOrgStore makes every caller the owner of the org they create in.
type owningOrgStore struct{ adminOrgStore }

func (*owningOrgStore) GetOrgMember(_ context.Context, orgID, userID string) (*domain.OrgMember, error) {
	return &domain.OrgMember{OrgID: orgID, UserID: userID, Role: domain.OrgRoleOwner}, nil
}

// Creating a read-only login is audited by project and role, never with a secret.
func TestCreatingAReadLoginIsAudited(t *testing.T) {
	audit := &recordingAudit{}
	h := &ProvisioningHandler{}
	h.SetAuditLog(audit)
	h.auditReaderLoginCreated(httptest.NewRequest(http.MethodPost, "/api/provision/"+oneTimeRotProject+"/read-login", nil), oneTimeRotProject)
	if len(audit.entries) != 1 || audit.entries[0].Action != auditDBReaderLoginCreated || audit.entries[0].ProjectID != oneTimeRotProject ||
		!strings.Contains(audit.entries[0].Details, "excalibase_reader") || strings.Contains(strings.ToLower(audit.entries[0].Details), "password") {
		t.Errorf("audit %+v, want one read-login entry naming the role and no secret", audit.entries)
	}
}

// EXC-956: a rotation that changed the read-only login and could not re-file a replica's copy says so in its
// answer and in the audit log, and never reads as a plain success.
func TestRotateNamesAndAuditsAReplicaWhoseReadOnlyLoginWasNotRefiled(t *testing.T) {
	audit := &recordingAudit{}
	r, _ := rotateRouterSeeded(t, audit, func(store *inMemoryInstanceStore, vault *fakeVault) {
		vault.data["projects/rot-proj/credentials/excalibase_reader"] = map[string]string{"username": "excalibase_reader", "password": "old-reader"}
		store.insts["rot-rep"] = &domain.DatabaseInstance{ProjectID: "rot-rep", OrgID: "org1", Status: "ACTIVE", DBType: domain.PostgreSQL,
			Kind: domain.KindReadReplica, SourceProjectID: oneTimeRotProject}
	})
	w := rotatePost(r, "")
	var answer struct {
		StaleReplicas []domain.StaleReplica `json:"staleReplicas"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil || w.Code != http.StatusOK || len(answer.StaleReplicas) != 1 || answer.StaleReplicas[0] != (domain.StaleReplica{ReplicaID: "rot-rep", Reason: domain.StaleReasonRefileFailed}) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var stale *domain.AuditEntry
	for _, entry := range audit.entries {
		if entry.Action == auditDBReplicaCredentialStale {
			stale = entry
		}
	}
	if stale == nil || !strings.Contains(stale.Details, "rot-rep") || strings.Contains(stale.Details, "old-reader") {
		t.Fatalf("audit %+v", audit.entries)
	}
}

// Replicas that could not be listed are said in the answer and the audit log, as a flag with no list.
func TestRotateSaysSoWhenTheReplicasCouldNotBeChecked(t *testing.T) {
	audit := &recordingAudit{}
	r, _ := rotateRouterSeeded(t, audit, func(store *inMemoryInstanceStore, vault *fakeVault) {
		vault.data["projects/rot-proj/credentials/excalibase_reader"] = map[string]string{"username": "excalibase_reader", "password": "old-reader"}
		store.findReplicasErr = errors.New("store down")
	})
	w := rotatePost(r, "")
	var answer map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &answer)
	if w.Code != http.StatusOK || answer["replicasUnchecked"] != true || answer["staleReplicas"] != nil {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	found := false
	for _, entry := range audit.entries {
		found = found || (entry.Action == auditDBReplicaCredentialStale && strings.Contains(entry.Details, `"unchecked":true`))
	}
	if !found {
		t.Fatalf("audit %+v", audit.entries)
	}
}

// Bug 58: sessions the primary could not end do not hide the new password; the answer flags it and the audit log says so.
func TestRotateShowsThePasswordAndFlagsOldSessionsThatCouldNotBeEnded(t *testing.T) {
	audit := &recordingAudit{}
	r, _ := rotateRouterWithKube(t, audit, nil, func(mock *k8s.MockClient) {
		mock.ExecAnswerStdin = func(stdin string) (string, error) {
			if strings.Contains(stdin, "pg_terminate_backend") {
				return "", errors.New("exec failed")
			}
			return "ALTER ROLE", nil
		}
	})
	w := rotatePost(r, "")
	var answer map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &answer)
	if w.Code != http.StatusOK || answer["password"] == "" || answer["password"] == nil || answer["oldSessionsOpen"] != true {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	found := false
	for _, entry := range audit.entries {
		found = found || (entry.Action == auditDBOldSessionsOpen && !strings.Contains(entry.Details, fmt.Sprint(answer["password"])))
	}
	if !found {
		t.Fatalf("audit %+v", audit.entries)
	}
}

// A clean reset carries neither new field.
func TestRotateCleanAnswerCarriesNoSessionFields(t *testing.T) {
	r, _ := rotateRouterSeeded(t, nil, nil)
	var answer map[string]any
	w := rotatePost(r, "")
	_ = json.Unmarshal(w.Body.Bytes(), &answer)
	if _, ok := answer["oldSessionsOpen"]; ok || answer["copiesCatchingUp"] != nil {
		t.Fatalf("%s", w.Body)
	}
}
