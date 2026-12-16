package enforce

import (
	"context"
	"net/http"
	"reflect"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/decision"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
	"github.com/excalibase/provisioning-poc/internal/sites"
)

func contextOf(user *domain.User, token *domain.AccessToken) context.Context {
	return auth.SetToken(auth.SetUser(context.Background(), user), token)
}

func credentialIn(user *domain.User, token *domain.AccessToken) Credential {
	return CredentialOf(contextOf(user, token))
}

func rowNamed(t *testing.T, method, pattern string) routepolicy.Row {
	t.Helper()
	index, err := routepolicy.Index()
	if err != nil {
		t.Fatal(err)
	}
	row, found := index[routepolicy.Key{Method: method, Pattern: pattern}]
	if !found {
		t.Fatalf("no row for %s %s", method, pattern)
	}
	return row
}

func TestCallerIsBuiltFromTheCredentialTheAuthMiddlewareSet(t *testing.T) {
	member := &domain.User{ID: "usr-1", Role: "user", Active: true}
	admin := &domain.User{ID: "usr-2", Role: "platform_admin", Active: true}
	row := rowNamed(t, http.MethodGet, "/api/provision/{projectId}/")
	hidden := rowNamed(t, http.MethodGet, "/api/admin/accounts/{userId}")
	cases := []struct {
		name string
		have Credential
		row  routepolicy.Row
		want decision.Caller
	}{
		{"anonymous", CredentialOf(context.Background()), row, decision.Caller{Anonymous: true}},
		{"a session", credentialIn(member, &domain.AccessToken{Scopes: auth.ScopeSession}), row, decision.Caller{UserID: "usr-1"}},
		{"a legacy all-purpose token", credentialIn(member, &domain.AccessToken{}), row, decision.Caller{UserID: "usr-1", NonSession: true}},
		{"a read-only personal token", credentialIn(member, &domain.AccessToken{Scopes: auth.ScopeRead}), row,
			decision.Caller{UserID: "usr-1", ReadOnly: true, Restricted: true}},
		{"an access key bound to a project", credentialIn(member, &domain.AccessToken{Scopes: "read,write", ProjectID: "proj-a", KeyID: "EXCKx"}), row,
			decision.Caller{UserID: "usr-1", Restricted: true, BoundProjectID: "proj-a"}},
		{"an access key that carries a policy", credentialIn(member, &domain.AccessToken{KeyID: "EXCKx", PolicyRef: "pol-1", PolicyOrgID: "org-a"}), row,
			decision.Caller{UserID: "usr-1", Restricted: true, KeyPolicyOrgID: "org-a"}},
		{"a legacy token bound to a project", credentialIn(member, &domain.AccessToken{ProjectID: "proj-a"}), row,
			decision.Caller{UserID: "usr-1", Restricted: true, BoundProjectID: "proj-a"}},
		{"a metrics key", credentialIn(member, &domain.AccessToken{Scopes: auth.ScopeMetricsRead, ProjectID: "proj-a"}), row,
			decision.Caller{UserID: "usr-1", ReadOnly: true, Restricted: true, MetricsKey: true, BoundProjectID: "proj-a"}},
		{"a platform admin on a route naming the permission", credentialIn(admin, &domain.AccessToken{Scopes: auth.ScopeSession}), hidden,
			decision.Caller{UserID: "usr-2", PlatformAdmin: true}},
		{"a platform admin on a tenant route", credentialIn(admin, &domain.AccessToken{Scopes: auth.ScopeSession}), row,
			decision.Caller{UserID: "usr-2", PlatformAdmin: true}},
		{"a service token", credentialIn(&domain.User{ID: "svc-1", Role: "platform_admin"}, &domain.AccessToken{Permissions: []string{"vault:read"}}), row,
			decision.Caller{UserID: "svc-1", PlatformAdmin: true, NonSession: true, Capabilities: []string{"vault:read"}}},
		{"a user with no token", credentialIn(member, nil), row, decision.Caller{UserID: "usr-1", NonSession: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.have.CallerFor(tc.row)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("caller = %+v\nwant     %+v", got, tc.want)
			}
		})
	}
}

func TestADeployTokenCallerCarriesItsSiteAndProject(t *testing.T) {
	creator := &domain.User{ID: "usr-1", Role: "user", Active: true}
	token := &domain.AccessToken{UserID: "usr-1", Scopes: auth.ScopeWrite, ProjectID: "proj-a"}
	ctx := sites.WithDeployToken(contextOf(creator, token), &sites.DeployToken{SiteID: "site-1", ProjectID: "proj-a"})
	got := CredentialOf(ctx).CallerFor(rowNamed(t, http.MethodPost, "/api/projects/{projectId}/sites/{siteId}/deploy"))
	want := decision.Caller{UserID: "usr-1", Restricted: true, SiteDeployToken: true, BoundSiteID: "site-1", BoundProjectID: "proj-a"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("caller = %+v\nwant     %+v", got, want)
	}
}

func TestCredentialIsACopyThatLaterChangesDoNotReach(t *testing.T) {
	token := &domain.AccessToken{Scopes: auth.ScopeRead, Permissions: []string{"vault:read"}}
	credential := CredentialOf(contextOf(&domain.User{ID: "usr-1"}, token))
	token.Scopes = auth.ScopeWrite
	token.Permissions[0] = "changed"
	got := credential.CallerFor(rowNamed(t, http.MethodGet, "/api/provision/{projectId}/"))
	if !got.ReadOnly || got.Capabilities[0] != "vault:read" {
		t.Fatalf("the credential followed a change made after the request was answered: %+v", got)
	}
}
