package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

var errMatrixIAM = errors.New("matrix store: no such thing")

// matrixIAMStore answers every call the IAM routes make with a failure that is not a refusal, so a request that gets
// past the gates is told apart from one a gate refused.
type matrixIAMStore struct{ handler.IAMBackend }

func (matrixIAMStore) ListPolicies(context.Context, string) ([]*storage.IAMPolicy, error) {
	return nil, errMatrixIAM
}
func (matrixIAMStore) CreatePolicy(context.Context, storage.PolicyDraft) (*storage.IAMPolicy, error) {
	return nil, errMatrixIAM
}
func (matrixIAMStore) GetPolicy(context.Context, string, string) (*storage.IAMPolicy, error) {
	return nil, errMatrixIAM
}
func (matrixIAMStore) EditPolicy(context.Context, storage.PolicyChange, []byte) (*storage.IAMPolicy, error) {
	return nil, errMatrixIAM
}
func (matrixIAMStore) DeletePolicy(context.Context, storage.PolicyChange) error { return errMatrixIAM }
func (matrixIAMStore) PolicyHolders(context.Context, string, storage.PolicyRef) ([]*storage.PolicyHolder, error) {
	return nil, errMatrixIAM
}
func (matrixIAMStore) Attachments(context.Context, string, string) ([]iam.Attachment, error) {
	return nil, errMatrixIAM
}
func (matrixIAMStore) AttachPolicy(context.Context, storage.AttachmentChange) error {
	return errMatrixIAM
}
func (matrixIAMStore) DetachPolicy(context.Context, storage.AttachmentChange) error {
	return errMatrixIAM
}

// matrixAccountStore has no method of its own: the gates refuse every matrix call before the store is reached.
type matrixAccountStore struct{ handler.ServiceAccountBackend }

// matrixIAMDirectory knows no project, so a policy that names one is refused before it reaches the store.
type matrixIAMDirectory struct{}

func (matrixIAMDirectory) FindProject(context.Context, string) (*domain.Project, error) {
	return nil, storage.ErrContainerNotFound
}
func (matrixIAMDirectory) ProjectForDatabase(context.Context, string) (*domain.Project, error) {
	return nil, storage.ErrContainerNotFound
}
func (matrixIAMDirectory) DatabaseKey(context.Context, string) (string, bool, error) {
	return "", false, nil
}

func matrixIAMHandler(members *fakePlatform) *handler.IAMHandler {
	return handler.NewIAMHandler(matrixIAMStore{}, members, matrixIAMDirectory{}).WithServiceAccounts(matrixAccountStore{})
}

// iamRouteCalls is every route of the IAM family, with a body where one is read.
var iamRouteCalls = []struct{ method, path, body string }{
	{http.MethodGet, "/api/orgs/org-a/iam/policies/", ""},
	{http.MethodPost, "/api/orgs/org-a/iam/policies/", `{"name":"p","document":{"version":1,"statements":[]}}`},
	{http.MethodGet, "/api/orgs/org-a/iam/policies/pol-1", ""},
	{http.MethodPut, "/api/orgs/org-a/iam/policies/pol-1", `{"document":{"version":1,"statements":[]}}`},
	{http.MethodDelete, "/api/orgs/org-a/iam/policies/pol-1", ""},
	{http.MethodGet, "/api/orgs/org-a/iam/policies/pol-1/holders", ""},
	{http.MethodGet, "/api/orgs/org-a/iam/members/u-1/policies/", ""},
	{http.MethodPost, "/api/orgs/org-a/iam/members/u-1/policies/", `{"policy":"ViewerAccess","scope":"*"}`},
	{http.MethodDelete, "/api/orgs/org-a/iam/members/u-1/policies/ViewerAccess?scope=*", ""},
	{http.MethodGet, "/api/orgs/org-a/iam/service-accounts/", ""},
	{http.MethodPost, "/api/orgs/org-a/iam/service-accounts/", `{"name":"deployer"}`},
	{http.MethodGet, "/api/orgs/org-a/iam/service-accounts/sa-1", ""},
	{http.MethodDelete, "/api/orgs/org-a/iam/service-accounts/sa-1", ""},
	{http.MethodPost, "/api/orgs/org-a/iam/service-accounts/sa-1/disable", ""},
	{http.MethodPost, "/api/orgs/org-a/iam/service-accounts/sa-1/enable", ""},
	{http.MethodGet, "/api/orgs/org-a/iam/service-accounts/sa-1/keys/", ""},
	{http.MethodPost, "/api/orgs/org-a/iam/service-accounts/sa-1/keys/", `{"expiresInDays":30}`},
	{http.MethodDelete, "/api/orgs/org-a/iam/service-accounts/sa-1/keys/EXSKabc", ""},
	{http.MethodGet, "/api/orgs/org-a/iam/service-accounts/sa-1/policies/", ""},
	{http.MethodPost, "/api/orgs/org-a/iam/service-accounts/sa-1/policies/", `{"policy":"ViewerAccess","scope":"*"}`},
	{http.MethodDelete, "/api/orgs/org-a/iam/service-accounts/sa-1/policies/ViewerAccess?scope=*", ""},
}

func iamRouter(t *testing.T, on bool) (http.Handler, callers) {
	t.Helper()
	cfg := config.AppConfig{DeploymentMode: "selfhosted"}
	router, who, _ := buildMatrixWith(t, cfg, func(d *handlerDeps) {
		d.orgHandler.SetOrgGuard(goodStandingGuard(fakestore.NewInstances()))
		if !on {
			d.features = features.NewStatic()
		}
	})
	return router, who
}

func callIAM(router http.Handler, token, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func TestIAMRoutesAnswer404WhileTheFlagIsOff(t *testing.T) {
	router, who := iamRouter(t, false)
	for _, call := range iamRouteCalls {
		if got := callIAM(router, who[callerDeveloper], call.method, call.path, call.body).Code; got != http.StatusNotFound {
			t.Errorf("%s %s with the flag off = %d, want 404", call.method, call.path, got)
		}
	}
}

func TestIAMRoutesAreMountedWhileTheFlagIsOn(t *testing.T) {
	router, who := iamRouter(t, true)
	for _, call := range iamRouteCalls {
		rec := callIAM(router, who[callerOtherOrg], call.method, call.path, call.body)
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "org not found") {
			t.Errorf("%s %s by someone outside the org = %d %s, want the org's own 404", call.method, call.path, rec.Code, rec.Body.String())
		}
		if got := callIAM(router, who[callerDeveloper], call.method, call.path, call.body).Code; got != http.StatusForbidden {
			t.Errorf("%s %s by a developer = %d, want 403", call.method, call.path, got)
		}
	}
}
