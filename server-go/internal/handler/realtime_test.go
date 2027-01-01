package handler

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/dbconn"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/go-chi/chi/v5"
)

const testLocalhost = "127.0.0.1"

// setupRealtimeRouter wires a RealtimeHandler with an in-memory instance
// store and a fake vault. Routes are mounted under /api/projects/{projectId}/realtime
// to match the production wiring; the handler reads `projectId` from the URL.
func setupRealtimeRouter(t *testing.T, vaultCreds map[string]string) (chi.Router, *inMemoryInstanceStore, *fakeVault) {
	t.Helper()
	v := newFakeVault()
	if vaultCreds != nil {
		v.Put("projects/proj-known/credentials/excalibase_app", vaultCreds)
	}
	insts := &inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{
		"proj-known": {ProjectID: "proj-known", OrgID: "default"},
	}}
	h := NewRealtimeHandler(insts, nil, v)
	h.SetPublicationName("custom_pub")

	r := chi.NewRouter()
	// Inject fake user so RequireAuth doesn't block — same pattern as vault tests.
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			user := &domain.User{ID: "u1", Username: "u", Role: "platform_admin", Active: true}
			next.ServeHTTP(w, r.WithContext(auth.SetUser(r.Context(), user)))
		})
	})
	r.Route("/api/projects/{projectId}/realtime", func(r chi.Router) { h.Routes(r) })
	return r, insts, v
}

// Each endpoint hit verifies one branch — invalid project, missing project,
// missing creds, or DB-connect failure (with a junk DSN). All resolve to
// 500-class responses, but they exercise the dial() pipeline + the per-method
// wrapper code that callers care about for coverage.

func TestRealtimeHandler_ListTables_InvalidProjectID(t *testing.T) {
	r, _, _ := setupRealtimeRouter(t, nil)
	req := httptest.NewRequest("GET", "/api/projects/bad..id/realtime/tables", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != 500 {
		t.Errorf("invalid id: got %d, want 500", w.Code)
	}
}

func TestRealtimeHandler_ListTables_VaultMissingCreds(t *testing.T) {
	r, _, _ := setupRealtimeRouter(t, nil) // no creds seeded
	req := httptest.NewRequest("GET", "/api/projects/proj-known/realtime/tables", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != 500 {
		t.Errorf("missing creds: got %d, want 500", w.Code)
	}
}

func TestRealtimeHandler_ListTables_DialFailure_DBUnreachable(t *testing.T) {
	r, _, _ := setupRealtimeRouter(t, map[string]string{
		"username": "u", "password": "p",
		"host": testLocalhost, "port": "1", "database": "x",
	})
	req := httptest.NewRequest("GET", "/api/projects/proj-known/realtime/tables", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	// DB connection refused on port 1 → ListTables returns error → 500.
	if w.Code != 500 {
		t.Errorf("dial failure: got %d, want 500", w.Code)
	}
}

func TestRealtimeHandler_EnableTable_DialFailure(t *testing.T) {
	r, _, _ := setupRealtimeRouter(t, map[string]string{
		"username": "u", "password": "p",
		"host": testLocalhost, "port": "1", "database": "x",
	})
	req := httptest.NewRequest("PUT", "/api/projects/proj-known/realtime/tables/public/posts", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), dbconn.NotRun) {
		t.Errorf("EnableTable dial-fail: got %d %s", w.Code, w.Body)
	}
}

func TestRealtimeHandler_DisableTable_DialFailure(t *testing.T) {
	r, _, _ := setupRealtimeRouter(t, map[string]string{
		"username": "u", "password": "p",
		"host": testLocalhost, "port": "1", "database": "x",
	})
	req := httptest.NewRequest("DELETE", "/api/projects/proj-known/realtime/tables/public/posts", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), dbconn.NotRun) {
		t.Errorf("DisableTable dial-fail: got %d %s", w.Code, w.Body)
	}
}

func TestRealtimeHandler_EnableAll_DialFailure(t *testing.T) {
	r, _, _ := setupRealtimeRouter(t, map[string]string{
		"username": "u", "password": "p",
		"host": testLocalhost, "port": "1", "database": "x",
	})
	req := httptest.NewRequest("POST", "/api/projects/proj-known/realtime/enable-all", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != 500 {
		t.Errorf("EnableAll: got %d, want 500", w.Code)
	}
}

func TestRealtimeHandler_DisableAll_DialFailure(t *testing.T) {
	r, _, _ := setupRealtimeRouter(t, map[string]string{
		"username": "u", "password": "p",
		"host": testLocalhost, "port": "1", "database": "x",
	})
	req := httptest.NewRequest("POST", "/api/projects/proj-known/realtime/disable-all", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != 500 {
		t.Errorf("DisableAll: got %d, want 500", w.Code)
	}
}

func TestRealtimeHandler_NewAndSetPublicationName(t *testing.T) {
	v := newFakeVault()
	insts := &inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{}}
	h := NewRealtimeHandler(insts, nil, v)
	if h.publicationName != "" {
		t.Error("publicationName should default to empty (service applies fallback)")
	}
	h.SetPublicationName("xyz")
	if h.publicationName != "xyz" {
		t.Errorf("publicationName: got %q, want xyz", h.publicationName)
	}
}

// EXC-650: a project database that accepts the connection and then never
// answers (a frozen or replaced pod) fails the toggle instead of holding it.
func TestRealtimeHandler_ListTables_SilentDatabaseFails(t *testing.T) {
	shortRealtimeIO(t)
	listener, err := net.Listen("tcp", testLocalhost+":0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { _ = conn.Close() })
		}
	}()
	t.Setenv("SCHEMA_DB_HOST", testLocalhost)
	t.Setenv("SCHEMA_DB_PORT", strconv.Itoa(listener.Addr().(*net.TCPAddr).Port))
	t.Setenv("SCHEMA_DB_SSLMODE", "disable")
	r, _, _ := setupRealtimeRouter(t, map[string]string{
		"username": "u", "password": "p", "host": "db.internal", "port": "5432", "database": "x",
	})
	done := make(chan int, 1)
	go func() {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", "/api/projects/proj-known/realtime/tables", nil))
		done <- w.Code
	}()
	select {
	case code := <-done:
		if code != 500 {
			t.Errorf("silent database: got %d, want 500", code)
		}
	case <-time.After(realtimeIOTimeout + 5*time.Second):
		t.Fatal("the request hung on a database that does not answer")
	}
}
