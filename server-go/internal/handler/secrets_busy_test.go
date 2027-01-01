package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/sharedvars"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// heldLock is a project's secrets lock another change kept until the wait for it was over.
type heldLock struct{}

func (heldLock) Acquire(context.Context) (storage.LeaderLease, bool, error) {
	return nil, false, context.DeadlineExceeded
}

func holdSecretsLock(t *testing.T) {
	t.Helper()
	edgefn.ShareSecretsLock(func(int64) storage.LeaderLock { return heldLock{} })
	t.Cleanup(func() { edgefn.ShareSecretsLock(nil) })
}

// EXC-1519: a script that repeats on "try again" gets the same answer wherever another change to the project's
// secrets is in the way.
func TestABusyProjectAnswersTheSameWhereverASecretIsChanged(t *testing.T) {
	var failDeploys atomic.Bool
	_, functions, functionRoutes := secretHandler(t, &failDeploys)
	vaultRoutes, v := setupVaultRouter(t)
	if _, err := v.Init(1, 1); err != nil {
		t.Fatal(err)
	}
	shared := newSharedMemVault()
	sharedRoutes := sharedRouter(sharedvars.New(shared, servingAlways), nil)
	holdSecretsLock(t)

	send := func(router http.Handler, method, path, body string) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder {
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
			return rec
		}
	}
	for name, change := range map[string]func() *httptest.ResponseRecorder{
		"set a function secret":    send(functionRoutes, http.MethodPost, secretsPath, `{"key":"API_KEY","value":"v"}`),
		"delete a function secret": send(functionRoutes, http.MethodDelete, secretsPath+"/API_KEY", ""),
		"write the vault path":     send(vaultRoutes, http.MethodPut, functionSecretsPath, `{"API_KEY":"v"}`),
		"delete the vault path":    send(vaultRoutes, http.MethodDelete, functionSecretsPath, ""),
		"set a shared variable": func() *httptest.ResponseRecorder {
			return callShared(sharedRoutes, http.MethodPut, "API_KEY", `{"value":"v"}`, domain.OrgRoleDeveloper, "")
		},
		"delete a shared variable": func() *httptest.ResponseRecorder {
			return callShared(sharedRoutes, http.MethodDelete, "API_KEY", "", domain.OrgRoleDeveloper, "")
		},
	} {
		t.Run(name, func(t *testing.T) {
			rec := change()
			if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "5" {
				t.Errorf("answered %d, Retry-After %q", rec.Code, rec.Header().Get("Retry-After"))
			}
			if !strings.Contains(rec.Body.String(), "retry in a moment") {
				t.Errorf("the answer does not say to try again: %s", rec.Body)
			}
		})
	}
	if stored, _ := functions.List(""); len(stored) != 0 || len(shared.secrets) != 0 {
		t.Errorf("a refused change was written: %v %v", stored, shared.secrets)
	}

	// A request that is wrong in itself is still told so, whoever holds the lock.
	rec := send(functionRoutes, http.MethodPost, secretsPath, `{"key":"not a name","value":"v"}`)()
	if rec.Code != http.StatusBadRequest || rec.Header().Get("Retry-After") != "" {
		t.Errorf("a wrong name answered %d, Retry-After %q", rec.Code, rec.Header().Get("Retry-After"))
	}
}
