package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/storagesvc"
	"github.com/go-chi/chi/v5"
)

// The resumable upload route for customer apps and the SDK (EXC-1076):
// /storage/v1/{project}/buckets/{bucket}/tus, authenticated like upload-url.
type tusAppFixture struct {
	router  *chi.Mux
	service *storagesvc.Service
	backend *storageBackendStub
}

func newTusAppFixture(t *testing.T) tusAppFixture {
	t.Helper()
	store := newInMemoryBucketStoreForTest()
	backend := newStorageBackendStub()
	svc := newStubbedStorageService(t, store, backend, nil)
	access := storagesvc.BucketAccess{"authenticated": {Read: storagesvc.ScopeAll, Write: storagesvc.ScopeAll}}
	if _, err := svc.CreateBucket(context.Background(), appProject, storagesvc.CreateBucketRequest{Name: "files", Access: access}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateBucket(context.Background(), appProject, storagesvc.CreateBucketRequest{Name: "other", Access: access}); err != nil {
		t.Fatal(err)
	}
	storage := NewStorageHandler(svc, nil)
	if err := storage.EnableResumableUploads(svc.TusComposer()); err != nil {
		t.Fatal(err)
	}
	cors := &fakeCorsStore{origins: map[string][]string{appProject: {appOrigin}}}
	h := NewEndUserStorageHandler(storage, endUserVerifierForTest(), cors)
	r := chi.NewRouter()
	r.Route("/storage/v1/{projectId}", h.Routes)
	return tusAppFixture{router: r, service: svc, backend: backend}
}

func (f tusAppFixture) do(method, path, token string, headers map[string]string, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Tus-Resumable", "1.0.0")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	return rec
}

func tusCreateHeaders(key string, extra ...string) map[string]string {
	md := "key " + tusMeta(key) + ",filetype " + tusMeta("text/plain")
	for _, e := range extra {
		md += "," + e
	}
	return map[string]string{"Upload-Length": "10", "Upload-Metadata": md}
}

const tusPath = appBucketPath + "/tus"

func TestAppTusRefusesWithoutAUsableToken(t *testing.T) {
	f := newTusAppFixture(t)
	for name, token := range map[string]string{"no token": "", "unknown token": "nope"} {
		if w := f.do("POST", tusPath, token, tusCreateHeaders("a.txt"), ""); w.Code != http.StatusUnauthorized {
			t.Errorf("%s: create got %d", name, w.Code)
		}
		if w := f.do("HEAD", tusPath+"/anything", token, nil, ""); w.Code != http.StatusUnauthorized {
			t.Errorf("%s: head got %d", name, w.Code)
		}
	}
}

func TestAppTusAppliesTheBucketsRuleAtCreate(t *testing.T) {
	f := newTusAppFixture(t)
	if w := f.do("POST", tusPath, anonToken, tusCreateHeaders("a.txt"), ""); w.Code != http.StatusForbidden {
		t.Errorf("a role the bucket does not let write: %d %s", w.Code, w.Body.String())
	}
	if w := f.do("POST", appProjectBucket("nope")+"/tus", aliceToken, tusCreateHeaders("a.txt"), ""); w.Code != http.StatusForbidden {
		t.Errorf("an unknown bucket is refused like a missing rule: %d", w.Code)
	}
}

func appProjectBucket(name string) string { return "/storage/v1/" + appProject + "/buckets/" + name }

func TestAppTusUploadGoesToTheRoutesBucketOnly(t *testing.T) {
	f := newTusAppFixture(t)
	other := "bucket " + tusMeta("other")
	w := f.do("POST", tusPath, aliceToken, tusCreateHeaders("a.txt", other), "")
	if w.Code != http.StatusBadRequest {
		t.Errorf("metadata naming another bucket: %d %s", w.Code, w.Body.String())
	}
}

func TestAppTusIDsBelongToTheCallerAndBucketThatMadeThem(t *testing.T) {
	f := newTusAppFixture(t)
	links := f.service.Links()
	storeID := "projects/" + appProject + "/buckets/bkt_1/.staging/upl_1+mpid"
	mine := links.SealID(tusAAD(appProject, "files", "7"), storeID)
	for name, tc := range map[string]struct{ path, token string }{
		"another user":   {tusPath + "/" + mine, bobToken},
		"another bucket": {appProjectBucket("other") + "/tus/" + mine, aliceToken},
		"a studio id":    {tusPath + "/" + links.SealID(appProject, storeID), aliceToken},
		"a raw store id": {tusPath + "/" + storeID, aliceToken},
	} {
		if w := f.do("HEAD", tc.path, tc.token, nil, ""); w.Code != http.StatusNotFound {
			t.Errorf("%s: got %d, want 404", name, w.Code)
		}
	}
}

func TestAppTusAStoreFaultSaysOneSentence(t *testing.T) {
	f := newTusAppFixture(t)
	w := f.do("POST", tusPath, aliceToken, tusCreateHeaders("a.txt"), "")
	if w.Code < 500 || w.Body.String() != errStorageFailed {
		t.Fatalf("a store fault must be one fixed sentence: %d %q", w.Code, w.Body.String())
	}
}

func TestAppTusPartsShareTheUploadCapWithThePutPath(t *testing.T) {
	f := newTusAppFixture(t)
	var held []func()
	for {
		release, err := f.service.TryAcquireUploadSlot()
		if err != nil {
			break
		}
		held = append(held, release)
	}
	w := f.do("PATCH", tusPath+"/"+f.service.Links().SealID(tusAAD(appProject, "files", "7"), "x"), aliceToken,
		map[string]string{"Upload-Offset": "0", "Content-Type": "application/offset+octet-stream"}, "abc")
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" {
		t.Fatalf("a part over the cap: %d %v", w.Code, w.Header())
	}
	held[0]()
	w = f.do("PATCH", tusPath+"/"+f.service.Links().SealID(tusAAD(appProject, "files", "7"), "x"), aliceToken,
		map[string]string{"Upload-Offset": "0", "Content-Type": "application/offset+octet-stream"}, "abc")
	if w.Code == http.StatusServiceUnavailable {
		t.Fatalf("a freed slot must let the part in: %d", w.Code)
	}
}

func TestAppTusAnswersTheProjectsOriginsForItsMethodsAndHeaders(t *testing.T) {
	f := newTusAppFixture(t)
	w := f.do("OPTIONS", tusPath, "", map[string]string{"Origin": appOrigin}, "")
	allow := w.Header().Get("Access-Control-Allow-Methods") + "|" + w.Header().Get("Access-Control-Allow-Headers")
	for _, want := range []string{"PATCH", "HEAD", "Upload-Offset", "Upload-Metadata", "Tus-Resumable", "Upload-Length"} {
		if !strings.Contains(allow, want) {
			t.Errorf("preflight does not allow %s: %s", want, allow)
		}
	}
	if w.Header().Get("Access-Control-Allow-Origin") != appOrigin {
		t.Errorf("origin: %v", w.Header())
	}
	post := f.do("POST", tusPath, aliceToken, map[string]string{"Origin": appOrigin, "Upload-Length": "10"}, "")
	if !strings.Contains(post.Header().Get("Access-Control-Expose-Headers"), "Location") || !strings.Contains(post.Header().Get("Access-Control-Expose-Headers"), "Upload-Offset") {
		t.Errorf("the client cannot read Location and Upload-Offset: %v", post.Header())
	}
}

func TestSignUploadURLRefusalNamesTheResumableRoute(t *testing.T) {
	f := newTusAppFixture(t)
	w := f.do("POST", appBucketPath+"/upload-url", aliceToken, nil, `{"key":"big","mimeType":"text/plain","size":70000000}`)
	body := w.Body.String()
	if w.Code != http.StatusBadRequest || !strings.Contains(body, "/storage/v1/"+appProject+"/buckets/files/tus") {
		t.Fatalf("the refusal must name the route: %d %s", w.Code, body)
	}
}
