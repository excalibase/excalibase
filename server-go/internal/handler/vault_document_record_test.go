package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
	"github.com/excalibase/provisioning-poc/pkg/vault"
	"github.com/go-chi/chi/v5"
)

// EXC-930: the engine reads credentials/excalibase_app and is answered with a
// DocumentDB project's document record, instead of its Postgres one, only
// while the feature is on, the project is a DocumentDB project, the caller is
// a service principal and the record's collections are declared.

const (
	documentProject  = "proj-doc1"
	appPath          = "projects/" + documentProject + "/credentials/excalibase_app"
	documentPath     = "projects/" + documentProject + "/credentials/excalibase_document"
	declaredText     = `[{"name":"orders"}]`
	postgresPassword = "pg-password"
)

func documentRecordFixture(collections string) map[string]string {
	return map[string]string{
		"engine": "documentdb", "tls": "required", "host": "gw.ns.svc", "port": "10260", "database": "appdb",
		"username": "excalibase_engine", "password": "mongo-password", "sslrootcert": "-----BEGIN CERTIFICATE-----",
		"collections": collections,
	}
}

type documentVault struct {
	h         *VaultHandler
	instances *fakestore.Instances
}

func newDocumentVault(t *testing.T, flags ...features.Feature) documentVault {
	t.Helper()
	h, instances := vaultHandlerWithProject(t, documentProject, "ACTIVE")
	instances.Items[documentProject].DocumentDB = true
	if err := h.v.Put(appPath, map[string]string{"host": "pg", "password": postgresPassword}); err != nil {
		t.Fatal(err)
	}
	if err := h.v.Put(documentPath, documentRecordFixture(declaredText)); err != nil {
		t.Fatal(err)
	}
	h.SetFeatures(features.NewStatic(flags...))
	return documentVault{h: h, instances: instances}
}

func (d documentVault) read(t *testing.T, token *domain.AccessToken, path string) map[string]string {
	t.Helper()
	r := chi.NewRouter()
	r.Get("/api/vault/secrets/*", d.h.GetSecret)
	req := httptest.NewRequest(http.MethodGet, "/api/vault/secrets/"+path, nil)
	ctx := auth.SetUser(req.Context(), &domain.User{ID: "op", Role: "platform_admin", Active: true})
	ctx = auth.SetToken(ctx, token)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req.WithContext(ctx))
	if w.Code != http.StatusOK {
		t.Fatalf("GET %s: %d %s", path, w.Code, w.Body.String())
	}
	var body map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return body
}

func humanToken() *domain.AccessToken { return &domain.AccessToken{Scopes: auth.ScopeSession} }

func TestOnlyAServicePrincipalIsServedTheDocumentRecord(t *testing.T) {
	d := newDocumentVault(t)
	asHuman := auth.SetToken(context.Background(), humanToken())
	if _, served, _ := d.h.documentRecordInstead(asHuman, appPath); served {
		t.Error("a caller that is not a service principal was handed the engine's login")
	}
	if _, served, _ := d.h.documentRecordInstead(context.Background(), appPath); served {
		t.Error("a caller with no token was handed the engine's login")
	}
	asService := auth.SetToken(context.Background(), serviceVaultToken())
	if _, served, _ := d.h.documentRecordInstead(asService, appPath); !served {
		t.Error("the service principal was not served")
	}
	for _, other := range []string{documentPath, "projects/" + documentProject + "/credentials/admin"} {
		if _, served, _ := d.h.documentRecordInstead(asService, other); served {
			t.Errorf("%s was answered with the document record", other)
		}
	}
}

func TestADocumentRecordWithoutDeclaredCollectionsIsNotServed(t *testing.T) {
	for _, collections := range []string{"[]", "", "null"} {
		d := newDocumentVault(t)
		if err := d.h.v.Put(documentPath, documentRecordFixture(collections)); err != nil {
			t.Fatal(err)
		}
		if got := d.read(t, serviceVaultToken(), appPath); got["password"] != postgresPassword {
			t.Errorf("collections %q: the engine was served an undeclared record", collections)
		}
	}
}

func TestAProjectThatIsNotDocumentDBIsNeverServedADocumentRecord(t *testing.T) {
	d := newDocumentVault(t)
	d.instances.Items[documentProject].DocumentDB = false
	if got := d.read(t, serviceVaultToken(), appPath); got["password"] != postgresPassword {
		t.Error("a project that is not DocumentDB was served a document record")
	}
}

func TestADocumentProjectWithNoRecordKeepsItsPostgresRecord(t *testing.T) {
	d := newDocumentVault(t)
	if err := d.h.v.Delete(documentPath); err != nil {
		t.Fatal(err)
	}
	if got := d.read(t, serviceVaultToken(), appPath); got["password"] != postgresPassword {
		t.Error("the project lost its Postgres record")
	}
}

func TestOneProjectsDocumentRecordIsNeverServedForAnother(t *testing.T) {
	d := newDocumentVault(t)
	other := "projects/proj-other/credentials/excalibase_app"
	if err := d.h.v.Put(other, map[string]string{"password": "other-pg"}); err != nil {
		t.Fatal(err)
	}
	if err := d.h.instances.Create(&domain.DatabaseInstance{ProjectID: "proj-other", OrgID: "org", Status: "ACTIVE", DocumentDB: true}); err != nil {
		t.Fatal(err)
	}
	if got := d.read(t, serviceVaultToken(), other); got["password"] != "other-pg" {
		t.Errorf("proj-other was served %v", got["engine"])
	}
}

func TestADocumentProjectStillAnswersPausedAndUnknown(t *testing.T) {
	d := newDocumentVault(t)
	for _, path := range []string{"projects/proj-unknown/credentials/excalibase_app"} {
		w := getVaultSecret(t, d.h, path)
		if w.Code != http.StatusNotFound {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
	d.instances.Items[documentProject].Status = "PAUSED"
	if w := getVaultSecret(t, d.h, appPath); w.Code != http.StatusLocked || strings.Contains(w.Body.String(), "mongo-password") {
		t.Errorf("a paused document project: %d %s", w.Code, w.Body.String())
	}
}

func TestAHandlerWithNoProjectStoreNeverServesADocumentRecord(t *testing.T) {
	d := newDocumentVault(t)
	d.h.instances = nil
	asService := auth.SetToken(context.Background(), serviceVaultToken())
	if _, served, _ := d.h.documentRecordInstead(asService, appPath); served {
		t.Error("a record was served with no way to know the project is DocumentDB")
	}
	if _, served, _ := d.h.documentRecordInstead(asService, "projects//credentials/excalibase_app"); served {
		t.Error("an empty project id was answered")
	}
}

func (d documentVault) answer(path string) *httptest.ResponseRecorder {
	r := chi.NewRouter()
	r.Get("/api/vault/secrets/*", d.h.GetSecret)
	req := httptest.NewRequest(http.MethodGet, "/api/vault/secrets/"+path, nil)
	ctx := auth.SetUser(req.Context(), &domain.User{ID: "op", Role: "platform_admin", Active: true})
	ctx = auth.SetToken(ctx, serviceVaultToken())
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req.WithContext(ctx))
	return w
}

func (d documentVault) status(t *testing.T, path string) int {
	t.Helper()
	w := d.answer(path)
	if strings.Contains(w.Body.String(), "mongo-password") || strings.Contains(w.Body.String(), postgresPassword) {
		t.Fatalf("an error body carried a secret: %s", w.Body.String())
	}
	return w.Code
}

func TestADeclaredRecordThatCannotBeServedFailsInsteadOfFallingBack(t *testing.T) {
	broken := documentRecordFixture(declaredText)
	delete(broken, "sslrootcert")
	d := newDocumentVault(t)
	if err := d.h.v.Put(documentPath, broken); err != nil {
		t.Fatal(err)
	}
	if got := d.status(t, appPath); got != http.StatusServiceUnavailable {
		t.Errorf("a declared but unservable record answered %d, want 503, never the Postgres record", got)
	}
}

func TestAnInstanceLookupFailureForTheEngineIsAnErrorNotAFallback(t *testing.T) {
	d := newDocumentVault(t)
	d.h.instances = failingInstances{d.instances}
	asService := auth.SetToken(context.Background(), serviceVaultToken())
	if _, served, err := d.h.documentRecordInstead(asService, appPath); err == nil || served {
		t.Errorf("a failed lookup answered served=%v err=%v", served, err)
	}
}

// EXC-1375: the engine's database login reads the project, and for DocumentDB one
// more record, after the secret itself.
func TestTheEnginesLoginEndsWhenALaterReadIsNotAnswered(t *testing.T) {
	shortLookups(t)
	for name, breakRead := range map[string]func(*testing.T, documentVault, chan struct{}){
		"the project": func(_ *testing.T, d documentVault, release chan struct{}) {
			d.h.instances = silentInstances{d.instances, new(atomic.Int32), release}
		},
		"the document record": func(t *testing.T, d documentVault, release chan struct{}) {
			d.h.v = vaultWithASilentDocumentRecord(t, release)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newDocumentVault(t)
			release := make(chan struct{})
			t.Cleanup(func() { close(release) })
			breakRead(t, d, release)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- d.answer(appPath) }()
			select {
			case w := <-answered:
				assertTryAgain(t, w)
			case <-time.After(callLookupTimeout + 3*time.Second):
				t.Errorf("still waiting after %s", callLookupTimeout+3*time.Second)
			}
		})
	}
}

// silentInstances answers the check before the secret and nothing after it.
type silentInstances struct {
	storage.InstanceStore
	reads   *atomic.Int32
	release chan struct{}
}

func (s silentInstances) FindByProjectID(projectID string) (*domain.DatabaseInstance, error) {
	if s.reads.Add(1) > 1 {
		<-s.release
	}
	return s.InstanceStore.FindByProjectID(projectID)
}

// silentDocumentRecord answers every secret but the document record.
type silentDocumentRecord struct {
	vault.VaultStore
	release chan struct{}
}

func (s silentDocumentRecord) GetSecret(path string) ([]byte, error) {
	if path == documentPath {
		<-s.release
	}
	return s.VaultStore.GetSecret(path)
}

func vaultWithASilentDocumentRecord(t *testing.T, release chan struct{}) *vault.Vault {
	t.Helper()
	v, err := vault.NewWithStore(silentDocumentRecord{vault.NewMemoryStore(), release})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.Init(1, 1); err != nil {
		t.Fatal(err)
	}
	if err := v.Put(appPath, map[string]string{"host": "pg", "password": postgresPassword}); err != nil {
		t.Fatal(err)
	}
	return v
}

type failingInstances struct{ storage.InstanceStore }

func (failingInstances) FindByProjectID(string) (*domain.DatabaseInstance, error) {
	return nil, errors.New("store down")
}

// failingSecretStore reads like the memory store until a path is marked to fail.
type failingSecretStore struct {
	*vault.MemoryStore
	failPath string
}

func (s *failingSecretStore) GetSecret(path string) ([]byte, error) {
	if path == s.failPath {
		return nil, errors.New("store unreachable")
	}
	return s.MemoryStore.GetSecret(path)
}

func TestAVaultReadFailureOnTheDocumentRecordIsAnErrorNotAFallback(t *testing.T) {
	d := newDocumentVault(t)
	store := &failingSecretStore{MemoryStore: vault.NewMemoryStore()}
	v, err := vault.NewWithStore(store)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.Init(1, 1); err != nil {
		t.Fatal(err)
	}
	for path, record := range map[string]map[string]string{
		appPath:      {"host": "pg", "password": postgresPassword},
		documentPath: documentRecordFixture(declaredText),
	} {
		if err := v.Put(path, record); err != nil {
			t.Fatal(err)
		}
	}
	d.h.v = v
	if got := d.read(t, serviceVaultToken(), appPath); got["engine"] != "documentdb" {
		t.Fatal("the control case was not served the document record")
	}
	store.failPath = documentPath
	if got := d.status(t, appPath); got != http.StatusServiceUnavailable {
		t.Errorf("a failed read of the document record answered %d, want 503, never the Postgres record", got)
	}
}
