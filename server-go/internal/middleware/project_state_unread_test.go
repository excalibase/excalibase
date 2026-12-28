package middleware

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// firstReadFails answers the first project read late or with an error, and every later one at once,
// as a database does that stalls for a moment.
type firstReadFails struct {
	storage.InstanceStore
	status string
	reads  atomic.Int32
	err    error
}

func (s *firstReadFails) FindByProjectID(id string) (*domain.DatabaseInstance, error) {
	if s.reads.Add(1) == 1 {
		if s.err != nil {
			return nil, s.err
		}
		time.Sleep(accessLookupTimeout + time.Second)
	}
	if s.status == "" {
		return nil, nil
	}
	return &domain.DatabaseInstance{ProjectID: id, OrgID: "o", Status: s.status, DBType: domain.PostgreSQL}, nil
}

// askAsTheEngine sends a request with a service token through the project gate.
func askAsTheEngine(store storage.InstanceStore, method, path string) (*httptest.ResponseRecorder, bool) {
	reached := false
	r := chi.NewRouter()
	r.Route("/api/provision/{projectId}", func(r chi.Router) {
		r.Use(CapabilityGate, RequireProjectAccess(store, nil))
		r.HandleFunc("/*", func(http.ResponseWriter, *http.Request) { reached = true })
	})
	req := httptest.NewRequest(method, "/api/provision/p"+path, nil)
	user := &domain.User{ID: "svc", Role: "platform_admin", Active: true, Kind: domain.UserKindService}
	token := &domain.AccessToken{UserID: "svc", Scopes: "read,write", Permissions: []string{"policies:read", "projects:wake"}}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req.WithContext(auth.SetToken(auth.SetUser(req.Context(), user), token)))
	return w, reached
}

// EXC-1375: a project whose state cannot be read may be restoring or on its way out, so nobody is let through.
func TestAServicesRequestIsNotLetThroughWhileTheProjectsStateCannotBeRead(t *testing.T) {
	for reason, err := range map[string]error{"late": nil, "refused": errors.New("no space left on device")} {
		for _, status := range []domain.ProvisioningStage{domain.StatusRestoring, domain.StatusDeleting} {
			for _, c := range [][2]string{{http.MethodPost, "/wake"}, {http.MethodGet, "/permissions"}} {
				t.Run(reason+" "+string(status)+c[1], func(t *testing.T) {
					t.Parallel()
					w, reached := askAsTheEngine(&firstReadFails{status: string(status), err: err}, c[0], c[1])
					if reached || w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" {
						t.Fatalf("let through %v, got %d %s, want 503 with Retry-After", reached, w.Code, w.Body)
					}
				})
			}
		}
	}
}

// The reverse: what the gate answered before, it answers when the read works.
func TestAServicesRequestIsAnsweredAsBeforeWhenTheProjectsStateIsRead(t *testing.T) {
	for status, want := range map[string]int{
		string(domain.StatusActive): http.StatusOK, string(domain.StatusRestoring): http.StatusConflict, "": http.StatusOK,
	} {
		store := &firstReadFails{status: status}
		store.reads.Store(1)
		if w, reached := askAsTheEngine(store, http.MethodPost, "/wake"); w.Code != want || reached != (want == http.StatusOK) {
			t.Errorf("status %q: %d reached %v, want %d", status, w.Code, reached, want)
		}
	}
}
