package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

var testAccount = ServiceAccountIdentity{AccountID: "sa-1", OrgID: "org-1", KeyID: "EXSKaaaa"}

func permitted(ctx context.Context) context.Context {
	ctx = WithServiceAccountPrincipal(ctx, testAccount)
	return WithServiceAccountPermit(ctx, ServiceAccountPermit{AccountID: "sa-1", OrgID: "org-1", ProjectID: "prj-1", TargetID: "prj-1", Action: "app:Deploy"})
}

func TestPermitIsHeldOnlyByTheAccountItWasGivenTo(t *testing.T) {
	if _, ok := ServiceAccountPermitOf(permitted(context.Background())); !ok {
		t.Fatal("the account the permit names does not hold it")
	}
	other := WithServiceAccountPrincipal(context.Background(), ServiceAccountIdentity{AccountID: "sa-2", OrgID: "org-1"})
	other = WithServiceAccountPermit(other, ServiceAccountPermit{AccountID: "sa-1", OrgID: "org-1"})
	elsewhere := WithServiceAccountPrincipal(context.Background(), ServiceAccountIdentity{AccountID: "sa-1", OrgID: "org-2"})
	elsewhere = WithServiceAccountPermit(elsewhere, ServiceAccountPermit{AccountID: "sa-1", OrgID: "org-1"})
	for name, ctx := range map[string]context.Context{
		"no principal":      WithServiceAccountPermit(context.Background(), ServiceAccountPermit{AccountID: "sa-1", OrgID: "org-1"}),
		"another account":   other,
		"another org":       elsewhere,
		"no permit":         WithServiceAccountPrincipal(context.Background(), testAccount),
		"a permit stripped": WithoutServiceAccountPrincipal(permitted(context.Background())),
	} {
		if _, ok := ServiceAccountPermitOf(ctx); ok {
			t.Errorf("%s: a permit was honoured", name)
		}
	}
}

func serveRequireAuth(ctx context.Context, method string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	handler := RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	handler.ServeHTTP(rec, httptest.NewRequest(method, "/x", nil).WithContext(ctx))
	return rec
}

func TestRequireAuthLetsAPermittedAccountThroughAndNoOtherUserlessCaller(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		if rec := serveRequireAuth(permitted(context.Background()), method); rec.Code != http.StatusNoContent {
			t.Errorf("%s permitted: %d", method, rec.Code)
		}
	}
	unpermitted := WithServiceAccountPrincipal(context.Background(), testAccount)
	if rec := serveRequireAuth(unpermitted, http.MethodGet); rec.Code != http.StatusUnauthorized {
		t.Errorf("an account no decision allowed: %d", rec.Code)
	}
	if rec := serveRequireAuth(context.Background(), http.MethodGet); rec.Code != http.StatusUnauthorized {
		t.Errorf("anonymous: %d", rec.Code)
	}
}
