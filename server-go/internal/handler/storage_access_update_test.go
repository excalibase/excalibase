package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/storagesvc"
	"github.com/go-chi/chi/v5"
)

const accessBucketPath = "/api/projects/proj-s/storage/buckets/avatars/access"

func storedRules() storagesvc.BucketAccess {
	return storagesvc.BucketAccess{"user": {Read: storagesvc.ScopeOwn, Write: storagesvc.ScopeOwn}}
}

func accessRouterWithRules(t *testing.T) (chi.Router, *inMemoryBucketStoreForTest) {
	t.Helper()
	r, store := newStorageRouter(t)
	created := doStorage(t, r, "POST", "/api/projects/proj-s/storage/buckets",
		map[string]any{"name": "avatars", "access": storedRules()})
	if created.Code != http.StatusCreated {
		t.Fatalf("create bucket: %d %s", created.Code, created.Body.String())
	}
	return r, store
}

func putAccess(r chi.Router, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPut, accessBucketPath, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func rulesOf(t *testing.T, store *inMemoryBucketStoreForTest) storagesvc.BucketAccess {
	t.Helper()
	bucket, err := store.GetBucket(context.Background(), "proj-s", "avatars")
	if err != nil || bucket == nil {
		t.Fatalf("get bucket: %v %v", bucket, err)
	}
	return bucket.Access
}

func refusedAccessUpdate(t *testing.T, body, sentence string) {
	t.Helper()
	r, store := accessRouterWithRules(t)
	w := putAccess(r, body)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), sentence) {
		t.Errorf("body %s: got %d %s, want 400 %q", body, w.Code, w.Body.String(), sentence)
	}
	if got := rulesOf(t, store); !reflect.DeepEqual(got, storedRules()) {
		t.Errorf("body %s changed the rules to %v", body, got)
	}
}

func TestUpdateBucketAccess_RefusesAWrongFieldAndLeavesTheRulesAlone(t *testing.T) {
	for _, body := range []string{
		`{"user":{"read":"own"}}`,
		`{"user":1}`,
		`{"acces":{}}`,
		`{"access":{},"public":true}`,
		`not json`,
	} {
		refusedAccessUpdate(t, body, "invalid request body")
	}
}

func TestUpdateBucketAccess_RefusesAMissingAccess(t *testing.T) {
	for _, body := range []string{`{}`, `{"access":null}`, `null`} {
		refusedAccessUpdate(t, body, "access is required")
	}
}

// The control for the refusals above: the same route does write, so a refusal is not a dead path.
func TestUpdateBucketAccess_ExplicitEmptyAccessClearsTheRules(t *testing.T) {
	r, store := accessRouterWithRules(t)
	if w := putAccess(r, `{"access":{}}`); w.Code != http.StatusOK {
		t.Fatalf("clear: %d %s", w.Code, w.Body.String())
	}
	if got := rulesOf(t, store); len(got) != 0 {
		t.Errorf("rules after clearing: %v", got)
	}
}

func TestUpdateBucketAccess_ValidBodyStillWorks(t *testing.T) {
	r, store := accessRouterWithRules(t)
	if w := putAccess(r, `{"access":{"staff":{"write":"all"}}}`); w.Code != http.StatusOK {
		t.Fatalf("update: %d %s", w.Code, w.Body.String())
	}
	want := storagesvc.BucketAccess{"staff": {Write: storagesvc.ScopeAll}}
	if got := rulesOf(t, store); !reflect.DeepEqual(got, want) {
		t.Errorf("rules: %v want %v", got, want)
	}
}
