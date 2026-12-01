package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func TestRequireSessionOrUnboundCredential(t *testing.T) {
	cases := map[string]struct {
		token *domain.AccessToken
		want  int
	}{
		"session":         {&domain.AccessToken{Scopes: ScopeSession}, http.StatusOK},
		"read only":       {&domain.AccessToken{Scopes: ScopeRead}, http.StatusOK},
		"legacy":          {&domain.AccessToken{}, http.StatusOK},
		"bound":           {&domain.AccessToken{Scopes: ScopeRead, ProjectID: "p1"}, http.StatusForbidden},
		"no token at all": {nil, http.StatusForbidden},
	}
	for name, c := range cases {
		next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
		request := httptest.NewRequest(http.MethodGet, "/", nil)
		if c.token != nil {
			request = request.WithContext(SetToken(request.Context(), c.token))
		}
		w := httptest.NewRecorder()
		RequireSessionOrUnboundCredential(next).ServeHTTP(w, request)
		if w.Code != c.want {
			t.Errorf("%s: %d, want %d", name, w.Code, c.want)
		}
	}
}
