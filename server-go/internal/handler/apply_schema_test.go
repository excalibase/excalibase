package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/go-chi/chi/v5"
)

func applySchemaRouter(h *FunctionHandler) chi.Router {
	r := chi.NewRouter()
	r.Post("/api/projects/{projectId}/schema/apply", h.ApplySchemaFromStore)
	return r
}

func TestApplySchemaFromStore_InvalidProjectID(t *testing.T) {
	store := edgefn.NewFunctionStore(t.TempDir())
	h := NewFunctionHandler(store, nil, nil, nil, nil, "")
	r := applySchemaRouter(h)

	req := httptest.NewRequest("POST", "/api/projects/..%2Fevil/schema/apply", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("invalid project id should 400, got %d", w.Code)
	}
}

func TestApplySchemaFromStore_NotConfigured(t *testing.T) {
	store := edgefn.NewFunctionStore(t.TempDir())
	h := NewFunctionHandler(store, nil, nil, nil, nil, "")
	// projectDBFn unset → 503.
	r := applySchemaRouter(h)
	req := httptest.NewRequest("POST", "/api/projects/proj_a/schema/apply", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("missing projectDBFn should 503, got %d", w.Code)
	}
}

func TestApplySchemaFromStore_NoSchemasAppliesZero(t *testing.T) {
	store := edgefn.NewFunctionStore(t.TempDir())
	// A function with no SchemaJSON → nothing to apply.
	if err := store.Save(&edgefn.Function{
		ID: "fn1", ProjectID: "proj_a", Name: "fn1",
		Files: []edgefn.File{{Path: "index.ts", Content: "export default () => new Response('ok')"}},
	}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	h := NewFunctionHandler(store, nil, nil, nil, nil, "")
	// DB resolver returns a nil DB; since no function carries SchemaJSON,
	// ApplySchema is never invoked, so the nil DB is never dereferenced.
	h.SetProjectDBFn(func(_ context.Context, _ string) (*sql.DB, error) {
		return nil, nil
	})
	r := applySchemaRouter(h)
	req := httptest.NewRequest("POST", "/api/projects/proj_a/schema/apply", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", w.Code, w.Body.String())
	}
	var resp map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp["status"] != "applied" {
		t.Errorf("status: got %v", resp["status"])
	}
}

// What the database refuses of the customer's own tables is theirs to correct; a database nobody reaches may pass.
func TestApplySchemaFromStore_SaysWhoCanCorrectIt(t *testing.T) {
	refused := func(context.Context, string) (*sql.DB, error) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		mock.ExpectBegin().WillReturnError(errors.New(`column "age" cannot be made unique`))
		return db, nil
	}
	lost := func(context.Context, string) (*sql.DB, error) { return nil, errors.New("no login of db-7") }
	for name, c := range map[string]struct {
		resolve    func(context.Context, string) (*sql.DB, error)
		want       int
		retryAfter string
	}{
		"the database refuses": {refused, http.StatusUnprocessableEntity, ""},
		"no way to it":         {lost, http.StatusServiceUnavailable, "10"},
	} {
		store := edgefn.NewFunctionStore(t.TempDir())
		if err := store.Save(&edgefn.Function{
			ID: "fn1", ProjectID: "proj_a", Name: "fn1", SchemaJSON: []byte(`{"tables":{"users":{"validator":{"type":"object"}}}}`),
			Files: []edgefn.File{{Path: "index.ts", Content: "export default () => new Response('ok')"}},
		}); err != nil {
			t.Fatal(err)
		}
		h := NewFunctionHandler(store, nil, nil, nil, nil, "")
		h.SetProjectDBFn(c.resolve)
		w := httptest.NewRecorder()
		applySchemaRouter(h).ServeHTTP(w, httptest.NewRequest("POST", "/api/projects/proj_a/schema/apply", nil))
		if w.Code != c.want || w.Header().Get(headerRetryAfter) != c.retryAfter {
			t.Errorf("%s: %d, Retry-After %q: %s", name, w.Code, w.Header().Get(headerRetryAfter), w.Body.String())
		}
	}
}
