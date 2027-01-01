package handler

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storagesvc"
	"github.com/go-chi/chi/v5"
)

// linkRig is the project routes and the link routes on a stub store, as the
// router mounts them.
type linkRig struct {
	r       chi.Router
	store   *inMemoryBucketStoreForTest
	backend *storageBackendStub
	svc     *storagesvc.Service
	bucket  *storagesvc.Bucket
}

func newLinkRig(t *testing.T) *linkRig {
	t.Helper()
	store := newInMemoryBucketStoreForTest()
	backend := newStorageBackendStub()
	svc := newStubbedStorageService(t, store, backend, nil)
	h := NewStorageHandler(svc, nil)
	r := chi.NewRouter()
	r.Route("/api/projects/{projectId}/storage", func(r chi.Router) { h.Routes(r) })
	r.Group(func(r chi.Router) { h.PublicRoutes(r) })
	bucket, err := svc.CreateBucket(context.Background(), "proj-s", storagesvc.CreateBucketRequest{Name: "files"})
	if err != nil {
		t.Fatal(err)
	}
	return &linkRig{r: r, store: store, backend: backend, svc: svc, bucket: bucket}
}

// asRequest turns a link we handed out into the request a client sends: path
// and query only, since the client reaches our host.
func asRequest(t *testing.T, method, link string, body io.Reader) *http.Request {
	t.Helper()
	parsed, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Scheme+"://"+parsed.Host != testLinkOrigin {
		t.Fatalf("the link is not on our own origin: %s", link)
	}
	return httptest.NewRequest(method, parsed.RequestURI(), body)
}

func (rig *linkRig) serve(req *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	rig.r.ServeHTTP(w, req)
	return w
}

func (rig *linkRig) mintUpload(t *testing.T, size int) *storagesvc.UploadURLResponse {
	t.Helper()
	out, err := rig.svc.SignUploadURL(context.Background(), "proj-s", "files", "FREE", storagesvc.UploadURLRequest{Key: "a.bin", MimeType: "application/octet-stream", Size: int64(size)})
	if err != nil {
		t.Fatalf("SignUploadURL: %v", err)
	}
	return out
}

func (rig *linkRig) put(t *testing.T, out *storagesvc.UploadURLResponse, body []byte, edit func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	req := asRequest(t, http.MethodPut, out.URL, bytes.NewReader(body))
	for k, v := range out.Headers {
		if k != "Content-Length" {
			req.Header.Set(k, v)
		}
	}
	if edit != nil {
		edit(req)
	}
	return rig.serve(req)
}

func TestUploadLinkTakesExactlyTheBodyItWasMadeFor(t *testing.T) {
	rig := newLinkRig(t)
	out := rig.mintUpload(t, 8)
	if w := rig.put(t, out, []byte("12345678"), nil); w.Code != http.StatusOK {
		t.Fatalf("PUT to the link: %d %s", w.Code, w.Body.String())
	}
	obj, err := rig.svc.ConfirmUpload(context.Background(), "proj-s", "files", "FREE", "u", storagesvc.ConfirmUploadRequest{Key: "a.bin", UploadID: out.UploadID})
	if err != nil || obj.Size != 8 {
		t.Fatalf("confirm after the PUT: %v %+v", err, obj)
	}
}

func TestUploadLinkRefusesAMismatch(t *testing.T) {
	cases := map[string]struct {
		body []byte
		edit func(*http.Request)
		want int
	}{
		"type":          {[]byte("12345678"), func(r *http.Request) { r.Header.Set("Content-Type", "text/html") }, http.StatusBadRequest},
		"no type":       {[]byte("12345678"), func(r *http.Request) { r.Header.Del("Content-Type") }, http.StatusBadRequest},
		"shorter":       {[]byte("1234567"), nil, http.StatusBadRequest},
		"longer":        {[]byte("123456789"), nil, http.StatusBadRequest},
		"chunked":       {[]byte("12345678"), func(r *http.Request) { r.ContentLength = -1 }, http.StatusBadRequest},
		"no signature":  {[]byte("12345678"), func(r *http.Request) { q := r.URL.Query(); q.Del("sig"); r.URL.RawQuery = q.Encode() }, http.StatusNotFound},
		"another size":  {[]byte("123456789"), func(r *http.Request) { q := r.URL.Query(); q.Set("size", "9"); r.URL.RawQuery = q.Encode() }, http.StatusNotFound},
		"other project": {[]byte("12345678"), func(r *http.Request) { r.URL.Path = strings.Replace(r.URL.Path, "proj-s", "proj-x", 1) }, http.StatusNotFound},
	}
	for name, tc := range cases {
		rig := newLinkRig(t)
		out := rig.mintUpload(t, 8)
		w := rig.put(t, out, tc.body, tc.edit)
		if w.Code != tc.want {
			t.Errorf("%s: got %d (%s), want %d", name, w.Code, w.Body.String(), tc.want)
		}
		if _, ok := rig.backend.lookup("/" + ".staging/" + out.UploadID); ok {
			t.Errorf("%s: a refused upload left bytes", name)
		}
	}
}

func TestLinkRoutesAnswerAnyOriginWithoutCredentials(t *testing.T) {
	rig := newLinkRig(t)
	out := rig.mintUpload(t, 8)
	req := asRequest(t, http.MethodOptions, out.URL, nil)
	req.Header.Set("Origin", "https://app.example.test")
	w := rig.serve(req)
	if w.Code != http.StatusNoContent || w.Header().Get("Access-Control-Allow-Origin") != "*" ||
		w.Header().Get("Access-Control-Allow-Credentials") != "" ||
		!strings.Contains(w.Header().Get("Access-Control-Allow-Methods"), "PUT") {
		t.Fatalf("preflight: %d %v", w.Code, w.Header())
	}
}

func (rig *linkRig) seed(t *testing.T, key, mime string, data []byte) string {
	t.Helper()
	ctx := context.Background()
	if err := rig.store.CreateObject(ctx, &storagesvc.Object{BucketID: rig.bucket.ID, Key: key, MimeType: mime, Size: int64(len(data))}); err != nil {
		t.Fatal(err)
	}
	rig.backend.putBytes(key, mime, data)
	out, err := rig.svc.SignDownloadURL(ctx, "proj-s", "files", key)
	if err != nil {
		t.Fatal(err)
	}
	return out.URL
}

func TestDownloadLinkStreamsWithRangeAndHeaders(t *testing.T) {
	rig := newLinkRig(t)
	link := rig.seed(t, "n.txt", "text/plain", []byte("0123456789"))

	full := rig.serve(asRequest(t, http.MethodGet, link, nil))
	if full.Code != http.StatusOK || full.Body.String() != "0123456789" || full.Header().Get("Content-Length") != "10" ||
		full.Header().Get("Accept-Ranges") != "bytes" || full.Header().Get("Content-Type") != "text/plain" ||
		full.Header().Get("X-Content-Type-Options") != "nosniff" || full.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("full read: %d %q %v", full.Code, full.Body.String(), full.Header())
	}
	req := asRequest(t, http.MethodGet, link, nil)
	req.Header.Set("Range", "bytes=2-4")
	part := rig.serve(req)
	if part.Code != http.StatusPartialContent || part.Body.String() != "234" || part.Header().Get("Content-Range") != "bytes 2-4/10" || part.Header().Get("Content-Length") != "3" {
		t.Fatalf("range read: %d %q %v", part.Code, part.Body.String(), part.Header())
	}
	req = asRequest(t, http.MethodGet, link, nil)
	req.Header.Set("Range", "bytes=50-60")
	if bad := rig.serve(req); bad.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("a range past the end: %d", bad.Code)
	}
	req = asRequest(t, http.MethodGet, link, nil)
	req.Header.Set("Range", "bytes=0-1,4-5")
	if multi := rig.serve(req); multi.Code != http.StatusOK || multi.Body.String() != "0123456789" {
		t.Fatalf("a multi-range is answered with the whole object: %d", multi.Code)
	}
	head := rig.serve(asRequest(t, http.MethodHead, link, nil))
	if head.Code != http.StatusOK || head.Body.Len() != 0 || head.Header().Get("Content-Length") != "10" {
		t.Fatalf("head: %d %v", head.Code, head.Header())
	}
	req = asRequest(t, http.MethodGet, link, nil)
	req.Header.Set("If-None-Match", `"stub-etag"`)
	if cached := rig.serve(req); cached.Code != http.StatusNotModified || cached.Body.Len() != 0 {
		t.Fatalf("conditional read: %d", cached.Code)
	}
}

func TestDownloadLinkOfAnActiveTypeIsServedAsInertDownload(t *testing.T) {
	rig := newLinkRig(t)
	link := rig.seed(t, "page.html", "text/html", []byte("<script>1</script>"))
	w := rig.serve(asRequest(t, http.MethodGet, link, nil))
	if w.Header().Get("Content-Disposition") != "attachment" || w.Header().Get("Content-Type") != "application/octet-stream" ||
		!strings.Contains(w.Header().Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("an active type must be an inert download: %v", w.Header())
	}
}

func TestDownloadLinkRefusalsAreOneAnswer(t *testing.T) {
	rig := newLinkRig(t)
	link := rig.seed(t, "n.txt", "text/plain", []byte("0123456789"))
	tamper := func(edit func(*http.Request)) *httptest.ResponseRecorder {
		req := asRequest(t, http.MethodGet, link, nil)
		edit(req)
		return rig.serve(req)
	}
	answers := map[string]*httptest.ResponseRecorder{
		"no signature": tamper(func(r *http.Request) { r.URL.RawQuery = "exp=" + r.URL.Query().Get("exp") }),
		"bad signature": tamper(func(r *http.Request) {
			q := r.URL.Query()
			q.Set("sig", "AAAA")
			r.URL.RawQuery = q.Encode()
		}),
		"expired": tamper(func(r *http.Request) {
			q := r.URL.Query()
			q.Set("exp", "1")
			r.URL.RawQuery = q.Encode()
		}),
		"other key":      tamper(func(r *http.Request) { r.URL.Path = strings.Replace(r.URL.Path, "n.txt", "x.txt", 1) }),
		"unknown bucket": tamper(func(r *http.Request) { r.URL.Path = strings.Replace(r.URL.Path, "/files/", "/nope/", 1) }),
		"other project":  tamper(func(r *http.Request) { r.URL.Path = strings.Replace(r.URL.Path, "proj-s", "proj-x", 1) }),
	}
	var first string
	for name, w := range answers {
		if w.Code != http.StatusNotFound {
			t.Errorf("%s: got %d", name, w.Code)
		}
		if first == "" {
			first = w.Body.String()
		}
		if w.Body.String() != first {
			t.Errorf("%s: the answer differs: %q vs %q", name, w.Body.String(), first)
		}
	}
}

// Nothing a storage route answers names the object store, the platform bucket
// or the internal bucket id (EXC-1076), not even when the store itself fails
// and its own error text names all three.
func TestNoStorageAnswerNamesTheObjectStore(t *testing.T) {
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`<Error><Code>InternalError</Code><Message>acct123.r2.cloudflarestorage.com ` + testPlatformBucket + ` bkt_leak</Message></Error>`))
	}))
	t.Cleanup(failing.Close)
	store := newInMemoryBucketStoreForTest()
	r2, err := storagesvc.NewR2Client(storagesvc.R2Config{AccessKeyID: "k", SecretAccessKey: "s", Endpoint: failing.URL, Bucket: testPlatformBucket, Retryer: retryAtOnce})
	if err != nil {
		t.Fatal(err)
	}
	svc := storagesvc.NewService(store, r2, nil)
	signer, _ := storagesvc.NewLinkSigner(testLinkOrigin, []byte("0123456789abcdef0123456789abcdef"))
	svc.SetLinkSigner(signer)
	h := NewStorageHandler(svc, nil)
	if err := h.EnableResumableUploads(svc.TusComposer()); err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	r.Route("/api/projects/{projectId}/storage", func(r chi.Router) { h.Routes(r) })
	r.Group(func(r chi.Router) { h.PublicRoutes(r) })
	ctx := context.Background()
	priv, _ := svc.CreateBucket(ctx, "proj-s", storagesvc.CreateBucketRequest{Name: "files"})
	pub, _ := svc.CreateBucket(ctx, "proj-s", storagesvc.CreateBucketRequest{Name: "pub", Public: true})
	for _, b := range []*storagesvc.Bucket{priv, pub} {
		_ = store.CreateObject(ctx, &storagesvc.Object{BucketID: b.ID, Key: "n.txt", MimeType: "text/plain", Size: 3})
	}
	signed, _ := svc.SignDownloadURL(ctx, "proj-s", "files", "n.txt")
	upload, _ := svc.SignUploadURL(ctx, "proj-s", "files", "FREE", storagesvc.UploadURLRequest{Key: "n.txt", MimeType: "text/plain", Size: 3})
	signedPath := func(link string) string { u, _ := url.Parse(link); return u.RequestURI() }

	tusReq := httptest.NewRequest("POST", "/api/projects/proj-s/storage/tus", nil)
	tusReq.Header.Set("Tus-Resumable", "1.0.0")
	tusReq.Header.Set("Upload-Length", "3")
	tusReq.Header.Set("Upload-Metadata", "bucket "+tusMeta("files")+",key "+tusMeta("n.txt")+",filetype "+tusMeta("text/plain"))
	requests := map[string]*http.Request{
		"signed read":   httptest.NewRequest("GET", signedPath(signed.URL), nil),
		"public read":   httptest.NewRequest("GET", "/storage/v1/object/public/proj-s/pub/n.txt", nil),
		"public origin": httptest.NewRequest("GET", "/storage/v1/public-origin/projects/proj-s/buckets/"+pub.ID+"/n.txt", nil),
		"upload": func() *http.Request {
			q := httptest.NewRequest("PUT", signedPath(upload.URL), strings.NewReader("abc"))
			q.Header.Set("Content-Type", "text/plain")
			return q
		}(),
		"tus create": tusReq,
		"tus bad id": httptest.NewRequest("HEAD", "/api/projects/proj-s/storage/tus/projects/proj-s/buckets/"+priv.ID+"/x", nil),
	}
	forbidden := []string{"bkt_", priv.ID, pub.ID, testPlatformBucket, "cloudflarestorage", "acct123", strings.TrimPrefix(failing.URL, "http://"), "127.0.0.1"}
	for name, req := range requests {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		var dump bytes.Buffer
		dump.WriteString(w.Body.String())
		_ = json.NewEncoder(&dump).Encode(w.Header())
		for _, bad := range forbidden {
			if strings.Contains(dump.String(), bad) {
				t.Errorf("%s: the answer shows %q: %d %s", name, bad, w.Code, dump.String())
			}
		}
		if name != "tus bad id" && w.Code < 400 {
			t.Errorf("%s: a failing store must fail the request, got %d", name, w.Code)
		}
	}
}

// The catalogue answers that succeed are read by the customer too: a bucket or
// object record must not carry the internal bucket id (EXC-1076).
func TestCatalogueAnswersCarryNoInternalBucketID(t *testing.T) {
	rig := newLinkRig(t)
	rig.r.Put("/api/projects/{projectId}/access/{bucket}", NewStorageHandler(rig.svc, nil).UpdateBucketAccess)
	rig.seed(t, "n.txt", "text/plain", []byte("abc"))
	const base = "/api/projects/proj-s/storage/buckets"
	requests := map[string]*http.Request{
		"create bucket":   httptest.NewRequest("POST", base, strings.NewReader(`{"name":"more"}`)),
		"list buckets":    httptest.NewRequest("GET", base, nil),
		"set access":      httptest.NewRequest("PUT", "/api/projects/proj-s/access/files", strings.NewReader(`{"access":{}}`)),
		"list objects":    httptest.NewRequest("GET", base+"/files/objects", nil),
		"object metadata": httptest.NewRequest("GET", base+"/files/objects/n.txt", nil),
	}
	for name, req := range requests {
		w := rig.serve(req)
		if w.Code >= 300 {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
		for _, bad := range []string{"bkt_", rig.bucket.ID, "bucketId"} {
			if strings.Contains(w.Body.String(), bad) {
				t.Errorf("%s: the answer shows %q: %s", name, bad, w.Body.String())
			}
		}
	}
}

func TestTusAnswersOnlyToSealedIDsOfItsOwnProject(t *testing.T) {
	r, h, _, _ := newTusStorageRouterWithBackend(t)
	links := h.svc.Links()
	own := links.SealID("proj-s", "projects/proj-s/buckets/bkt_1/.staging/upl_1+mpid")
	for name, id := range map[string]string{
		"a raw store key":      "projects/proj-s/buckets/bkt_1/.staging/upl_1+mpid",
		"another project's id": links.SealID("proj-other", "projects/proj-other/buckets/bkt_9/x+y"),
		"a damaged sealed id":  own[:30] + flip(own[30]) + own[31:],
		"an id of nothing":     "AAAA",
		"a path-traversal id":  "../../x",
	} {
		req := httptest.NewRequest("HEAD", "/api/projects/proj-s/storage/tus/"+id, nil)
		req.Header.Set("Tus-Resumable", "1.0.0")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusNotFound {
			t.Errorf("%s: got %d, want 404", name, w.Code)
		}
	}
}

func flip(c byte) string {
	if c == 'A' {
		return "B"
	}
	return "A"
}

func TestTusServerFaultsCarryOneFixedSentence(t *testing.T) {
	rec := httptest.NewRecorder()
	w := &tusLocationRewriter{ResponseWriter: rec, mountPath: "/m", seal: func(s string) string { return s }}
	w.Header().Set("Content-Length", "75")
	w.WriteHeader(http.StatusInternalServerError)
	_, _ = w.Write([]byte("operation error S3: UploadPart, https://acct123.r2.cloudflarestorage.com/platform/projects/p/buckets/bkt_1"))
	_, _ = w.Write([]byte(" more"))
	if rec.Body.String() != errStorageFailed || rec.Header().Get("Content-Length") != "24" {
		t.Fatalf("a server fault must say one sentence: %q %v", rec.Body.String(), rec.Header())
	}
	ok := httptest.NewRecorder()
	w = &tusLocationRewriter{ResponseWriter: ok, mountPath: "/m", seal: func(s string) string { return s }}
	w.WriteHeader(http.StatusBadRequest)
	_, _ = w.Write([]byte("quota exceeded"))
	if ok.Body.String() != "quota exceeded" {
		t.Fatalf("a refusal for the caller keeps its words: %q", ok.Body.String())
	}
}

func TestLinkTokensNeverOutliveTheirTTL(t *testing.T) {
	rig := newLinkRig(t)
	link := rig.seed(t, "n.txt", "text/plain", []byte("0123456789"))
	exp := asRequest(t, http.MethodGet, link, nil).URL.Query().Get("exp")
	if exp == "" {
		t.Fatal("a private link carries an expiry")
	}
	if secs := time.Until(time.Unix(mustInt(t, exp), 0)); secs > 5*time.Minute+time.Second || secs <= 0 {
		t.Fatalf("expiry %v away", secs)
	}
}

func mustInt(t *testing.T, s string) int64 {
	t.Helper()
	var n int64
	for _, c := range s {
		n = n*10 + int64(c-'0')
	}
	return n
}

func tusMeta(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func TestOpenTusIDGivesTheStoreIDOnlyForASealedIDOfTheSameProject(t *testing.T) {
	signer, _ := storagesvc.NewLinkSigner(testLinkOrigin, []byte("0123456789abcdef0123456789abcdef"))
	raw := "projects/proj-s/buckets/bkt_1/.staging/upl_1+mpid"
	if got, err := openTusID(signer, "proj-s", signer.SealID("proj-s", raw)); err != nil || got != raw {
		t.Fatalf("own sealed id: %q %v", got, err)
	}
	if got, err := openTusID(signer, "proj-s", ""); err != nil || got != "" {
		t.Fatalf("collection root: %q %v", got, err)
	}
	if _, err := openTusID(signer, "proj-other", signer.SealID("proj-s", raw)); err == nil {
		t.Fatal("another project opened the id")
	}
	if _, err := openTusID(signer, "proj-s", raw); err == nil {
		t.Fatal("a raw store key was accepted")
	}
}

// No storage handler redirects: a redirect carries the client to an address we
// chose, and the only address that may reach a customer is our own (EXC-1076).
func TestStorageHandlersNeverRedirect(t *testing.T) {
	files, err := filepath.Glob("storage*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(src), "http.Redirect(") || strings.Contains(string(src), "StatusFound") {
			t.Errorf("%s redirects", file)
		}
	}
}
