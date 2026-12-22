package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/storagesvc"
	"github.com/go-chi/chi/v5"
)

// newStorageRouter wires the project-scoped (user-facing) storage routes with
// an in-memory bucket store + offline R2 client, under the real
// /api/projects/{projectId}/storage path shape.
func newStorageRouter(t *testing.T) (chi.Router, *inMemoryBucketStoreForTest) {
	r, store, _ := newStorageRouterWithBackend(t)
	return r, store
}

// newStorageRouterWithBackend also hands back the blob plane the service
// reads objects back from.
func newStorageRouterWithBackend(t *testing.T) (chi.Router, *inMemoryBucketStoreForTest, *storageBackendStub) {
	t.Helper()
	store := newInMemoryBucketStoreForTest()
	backend := newStorageBackendStub()
	h := NewStorageHandler(newStubbedStorageService(t, store, backend, nil), nil)

	r := chi.NewRouter()
	r.Route("/api/projects/{projectId}/storage", func(r chi.Router) {
		h.Routes(r)
		r.Put("/buckets/{bucket}/access", h.UpdateBucketAccess)
	})
	r.Group(func(r chi.Router) { h.PublicRoutes(r) })
	return r, store, backend
}

func storageJSON(t *testing.T, v any) *bytes.Reader {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return bytes.NewReader(b)
}

func doStorage(t *testing.T, r chi.Router, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var rdr *bytes.Reader
	if body != nil {
		rdr = storageJSON(t, body)
	} else {
		rdr = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, rdr)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestStorageRoutes_BucketLifecycle(t *testing.T) {
	r, _ := newStorageRouter(t)
	base := "/api/projects/proj-s/storage"

	// Empty list initially.
	if w := doStorage(t, r, "GET", base+"/buckets", nil); w.Code != http.StatusOK {
		t.Fatalf("list buckets: %d body=%s", w.Code, w.Body.String())
	}

	// Create.
	w := doStorage(t, r, "POST", base+"/buckets", map[string]any{"name": "avatars", "public": true})
	if w.Code != http.StatusCreated {
		t.Fatalf("create bucket: %d body=%s", w.Code, w.Body.String())
	}

	// List now returns one.
	w = doStorage(t, r, "GET", base+"/buckets", nil)
	var buckets []storagesvc.Bucket
	json.Unmarshal(w.Body.Bytes(), &buckets)
	if len(buckets) != 1 || buckets[0].Name != "avatars" {
		t.Errorf("list after create: %+v", buckets)
	}

	// Delete.
	if w := doStorage(t, r, "DELETE", base+"/buckets/avatars", nil); w.Code != http.StatusNoContent {
		t.Errorf("delete bucket: %d body=%s", w.Code, w.Body.String())
	}
}

func TestStorageRoutes_CreateBucket_BadJSON(t *testing.T) {
	r, _ := newStorageRouter(t)
	req := httptest.NewRequest("POST", "/api/projects/proj-s/storage/buckets", bytes.NewReader([]byte("{not json")))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("bad json: got %d", w.Code)
	}
}

func TestStorageRoutes_CreateBucket_InvalidName(t *testing.T) {
	r, _ := newStorageRouter(t)
	w := doStorage(t, r, "POST", "/api/projects/proj-s/storage/buckets", map[string]any{"name": "X"})
	if w.Code != http.StatusBadRequest {
		t.Errorf("invalid name: got %d body=%s", w.Code, w.Body.String())
	}
}

func TestStorageRoutes_ObjectLifecycle(t *testing.T) {
	r, _, backend := newStorageRouterWithBackend(t)
	base := "/api/projects/proj-s/storage"
	_ = doStorage(t, r, "POST", base+"/buckets", map[string]any{"name": "files"})

	// Sign an upload URL.
	w := doStorage(t, r, "POST", base+"/buckets/files/upload-url", map[string]any{
		"key": "a.txt", "mimeType": "text/plain", "size": 10,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("sign upload: %d body=%s", w.Code, w.Body.String())
	}

	// Confirm the upload (records metadata) by the id it was staged under.
	var signed struct {
		UploadID string `json:"uploadId"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &signed); err != nil {
		t.Fatalf("decode upload url: %v", err)
	}
	backend.put(stagingKeyPrefix+signed.UploadID, 10, "text/plain")
	w = doStorage(t, r, "POST", base+"/buckets/files/confirm-upload", map[string]any{
		"key": "a.txt", "uploadId": signed.UploadID, "etag": "e1",
	})
	if w.Code != http.StatusCreated {
		t.Fatalf("confirm: %d body=%s", w.Code, w.Body.String())
	}

	// List objects.
	w = doStorage(t, r, "GET", base+"/buckets/files/objects", nil)
	var list storagesvc.ListObjectsResponse
	json.Unmarshal(w.Body.Bytes(), &list)
	if len(list.Objects) != 1 {
		t.Errorf("list objects: got %d, want 1", len(list.Objects))
	}

	// Metadata probe (exists).
	if w := doStorage(t, r, "GET", base+"/buckets/files/objects/a.txt", nil); w.Code != http.StatusOK {
		t.Errorf("metadata exists: got %d", w.Code)
	}

	// Sign a download URL for a private bucket.
	if w := doStorage(t, r, "GET", base+"/buckets/files/download-url/a.txt", nil); w.Code != http.StatusOK {
		t.Errorf("download url: got %d body=%s", w.Code, w.Body.String())
	}

	// Delete the object: 204 means both the bytes and the row are gone.
	if w := doStorage(t, r, "DELETE", base+"/buckets/files/objects/a.txt", nil); w.Code != http.StatusNoContent {
		t.Errorf("delete object: want 204, got %d body=%s", w.Code, w.Body.String())
	}
}

func TestStorageRoutes_GetObjectMetadata_NotFound(t *testing.T) {
	r, _ := newStorageRouter(t)
	base := "/api/projects/proj-s/storage"
	_ = doStorage(t, r, "POST", base+"/buckets", map[string]any{"name": "files"})
	w := doStorage(t, r, "GET", base+"/buckets/files/objects/ghost.txt", nil)
	if w.Code != http.StatusNotFound {
		t.Errorf("metadata missing: got %d", w.Code)
	}
}

func TestStorageRoutes_PublicGetObject_ServesTheBytesOnOurHost(t *testing.T) {
	r, store, backend := newStorageRouterWithBackend(t)
	base := "/api/projects/proj-s/storage"
	_ = doStorage(t, r, "POST", base+"/buckets", map[string]any{"name": "pub", "public": true})
	bucket, _ := store.GetBucket(context.Background(), "proj-s", "pub")
	_ = store.CreateObject(context.Background(), &storagesvc.Object{BucketID: bucket.ID, Key: "logo.png", MimeType: "image/png"})
	backend.putBytes("logo.png", "image/png", []byte("PNGDATA"))

	req := httptest.NewRequest("GET", "/storage/v1/object/public/proj-s/pub/logo.png", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK || w.Body.String() != "PNGDATA" {
		t.Fatalf("public object should be served, got %d body=%q", w.Code, w.Body.String())
	}
	if loc := w.Header().Get("Location"); loc != "" {
		t.Errorf("a public read must not redirect to the object store: %s", loc)
	}
	if w.Header().Get("Content-Type") != "image/png" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("headers: %v", w.Header())
	}
}

// A private bucket on the public path is the same 404 as a missing object, so
// the path does not say which buckets exist.
func TestStorageRoutes_PublicGetObject_PrivateBucketIsTheSame404(t *testing.T) {
	r, _ := newStorageRouter(t)
	base := "/api/projects/proj-s/storage"
	_ = doStorage(t, r, "POST", base+"/buckets", map[string]any{"name": "priv"})

	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		return w
	}
	private := get("/storage/v1/object/public/proj-s/priv/x.txt")
	unknown := get("/storage/v1/object/public/proj-s/nope/x.txt")
	if private.Code != http.StatusNotFound || private.Body.String() != unknown.Body.String() || unknown.Code != http.StatusNotFound {
		t.Errorf("private %d %q vs unknown %d %q", private.Code, private.Body.String(), unknown.Code, unknown.Body.String())
	}
}

func TestStorageRoutes_BucketAccessRules(t *testing.T) {
	r, _ := newStorageRouter(t)
	const base = "/api/projects/proj_a/storage/buckets"
	created := doStorage(t, r, "POST", base, map[string]any{
		"name":   "avatars",
		"access": map[string]any{"authenticated": map[string]string{"read": "own", "write": "own"}},
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", created.Code, created.Body.String())
	}
	updated := doStorage(t, r, "PUT", base+"/avatars/access", map[string]any{
		"access": map[string]any{"staff": map[string]string{"write": "all"}},
	})
	if updated.Code != http.StatusOK {
		t.Fatalf("update: %d %s", updated.Code, updated.Body.String())
	}
	var bucket storagesvc.Bucket
	_ = json.Unmarshal(updated.Body.Bytes(), &bucket)
	if bucket.Access["staff"].Write != storagesvc.ScopeAll || len(bucket.Access) != 1 {
		t.Errorf("access after update: %+v", bucket.Access)
	}
	if w := doStorage(t, r, "PUT", base+"/avatars/access", map[string]any{
		"access": map[string]any{"staff": map[string]string{"write": "everything"}},
	}); w.Code != http.StatusBadRequest {
		t.Errorf("bad scope: %d", w.Code)
	}
	if w := doStorage(t, r, "PUT", base+"/missing/access", map[string]any{"access": map[string]any{}}); w.Code != http.StatusNotFound {
		t.Errorf("unknown bucket: %d", w.Code)
	}
	bad := httptest.NewRequest("PUT", base+"/avatars/access", bytes.NewReader([]byte("{")))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, bad)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("bad json: %d", rec.Code)
	}
}

func TestStorageRoutes_PublicOrigin_ServesOnlyPublicBucketObjects(t *testing.T) {
	r, store, backend := newStorageRouterWithBackend(t)
	backend.putBytes("logo.png", "image/png", []byte("PNGDATA"))
	ctx := context.Background()
	for _, b := range []*storagesvc.Bucket{
		{ID: "pub-id", ProjectID: "proj-s", Name: "pub", Public: true, Status: storagesvc.BucketStatusActive},
		{ID: "priv-id", ProjectID: "proj-s", Name: "priv", Status: storagesvc.BucketStatusActive},
	} {
		if err := store.CreateBucket(ctx, b); err != nil {
			t.Fatal(err)
		}
		if err := store.CreateObject(ctx, &storagesvc.Object{BucketID: b.ID, Key: "logo.png", MimeType: "image/png"}); err != nil {
			t.Fatal(err)
		}
	}
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		return w
	}
	if w := get("/storage/v1/public-origin/projects/proj-s/buckets/pub-id/logo.png"); w.Code != http.StatusOK || w.Body.String() != "PNGDATA" || w.Header().Get("Location") != "" {
		t.Fatalf("a public bucket's object is served from our host: %d %q", w.Code, w.Body.String())
	}
	private := get("/storage/v1/public-origin/projects/proj-s/buckets/priv-id/logo.png")
	unknown := get("/storage/v1/public-origin/projects/proj-s/buckets/ghost-id/logo.png")
	missing := get("/storage/v1/public-origin/projects/proj-s/buckets/pub-id/ghost.png")
	for name, w := range map[string]*httptest.ResponseRecorder{"private": private, "unknown bucket": unknown, "unknown key": missing} {
		if w.Code != http.StatusNotFound || w.Header().Get("Location") != "" {
			t.Errorf("%s: want 404 and no redirect, got %d", name, w.Code)
		}
	}
	if private.Body.String() != unknown.Body.String() {
		t.Errorf("a private object must be indistinguishable from an unknown one: %q vs %q", private.Body.String(), unknown.Body.String())
	}
}

// A public link escapes its key once (PublicURL), so the origin must decode it exactly once: a key holding %, ? or #
// reaches its own object, never another one of the same bucket.
func TestStorageRoutes_PublicOrigin_DecodesTheKeyExactlyOnce(t *testing.T) {
	r, store, backend := newStorageRouterWithBackend(t)
	ctx := context.Background()
	if err := store.CreateBucket(ctx, &storagesvc.Bucket{ID: "pub-id", ProjectID: "proj-s", Name: "pub", Public: true, Status: storagesvc.BucketStatusActive}); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"a%20b.png", "x?y", "100%.png", "dir/c#d.png"} {
		if err := store.CreateObject(ctx, &storagesvc.Object{BucketID: "pub-id", Key: key, MimeType: "image/png"}); err != nil {
			t.Fatal(err)
		}
		backend.putBytes(key, "image/png", []byte("bytes of "+key))
	}
	get := func(path string) int {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		return w.Code
	}
	base := "/storage/v1/public-origin/projects/proj-s/buckets/pub-id/"
	// x%3fy is a valid but non-canonical escape: Go then keeps RawPath and chi hands over the raw segment.
	for _, path := range []string{"a%2520b.png", "x%3Fy", "x%3fy", "100%25.png", "dir/c%23d.png"} {
		if code := get(base + path); code != http.StatusOK {
			t.Errorf("%s: want 200, got %d", path, code)
		}
	}
	// "a b.png" does not exist: a single-escaped space must not be decoded twice onto "a%20b.png" or the reverse.
	if code := get(base + "a%20b.png"); code != http.StatusNotFound {
		t.Errorf("a%%20b.png names the key \"a b.png\", which does not exist: want 404, got %d", code)
	}
}
