package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-966: a bastion grant opens the bastion's calls only on the bastion's own
// principal, so a grant that reached another account by any path is no use.
func TestRequireCapabilityAdmitsABastionGrantOnlyOnTheBastion(t *testing.T) {
	token := &domain.AccessToken{Permissions: []string{"sshbastion:keys:read"}}
	callers := map[string]struct {
		user *domain.User
		want int
	}{
		"the bastion":            {&domain.User{ID: "b", Username: domain.SSHBastionPrincipal, Kind: domain.UserKindService}, http.StatusOK},
		"another service":        {&domain.User{ID: "o", Username: "svc-other", Kind: domain.UserKindService}, http.StatusForbidden},
		"a human of that name":   {&domain.User{ID: "h", Username: domain.SSHBastionPrincipal, Kind: domain.UserKindHuman}, http.StatusForbidden},
		"no user in the context": {nil, http.StatusForbidden},
	}
	for name, caller := range callers {
		t.Run(name, func(t *testing.T) {
			reached := false
			gate := RequireCapability(SSHBastionKeysReadCapability())(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
			req := httptest.NewRequest(http.MethodGet, "/internal/ssh/keys", nil)
			ctx := auth.SetToken(req.Context(), token)
			if caller.user != nil {
				ctx = auth.SetUser(ctx, caller.user)
			}
			w := httptest.NewRecorder()
			gate.ServeHTTP(w, req.WithContext(ctx))
			if w.Code != caller.want || reached != (caller.want == http.StatusOK) {
				t.Fatalf("code = %d reached = %v, want %d", w.Code, reached, caller.want)
			}
		})
	}
}

// A grant that is not the bastion's keeps working for whoever holds it.
func TestRequireCapabilityLeavesOtherGrantsAlone(t *testing.T) {
	want := auth.ProjectInfoReadCapability()
	reached := false
	gate := RequireCapability(want)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	ctx := auth.SetToken(req.Context(), &domain.AccessToken{Permissions: []string{want.String()}})
	ctx = auth.SetUser(ctx, &domain.User{ID: "g", Username: "svc-graphql", Kind: domain.UserKindService})
	w := httptest.NewRecorder()
	gate.ServeHTTP(w, req.WithContext(ctx))
	if w.Code != http.StatusOK || !reached {
		t.Fatalf("code = %d reached = %v", w.Code, reached)
	}
}
