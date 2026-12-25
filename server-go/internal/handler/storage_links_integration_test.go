//go:build integration

package handler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storagesvc"
	"github.com/go-chi/chi/v5"
)

// linkIntegrationRig is the real service on a real S3 API (LocalStack), with
// the routes a customer's links point at (EXC-1076).
func linkIntegrationRig(t *testing.T, ctx context.Context) (chi.Router, *storagesvc.Service, string) {
	t.Helper()
	const platformBucket = "excalibase-int-links"
	_, endpoint := startLocalStackS3(ctx, t, platformBucket)
	store := newInMemoryBucketStoreForTest()
	r2, err := storagesvc.NewR2Client(storagesvc.R2Config{AccessKeyID: "test", SecretAccessKey: "test", Region: "us-east-1", Endpoint: endpoint, Bucket: platformBucket})
	if err != nil {
		t.Fatal(err)
	}
	svc := storagesvc.NewService(store, r2, nil)
	signer, err := storagesvc.NewLinkSigner(testLinkOrigin, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	svc.SetLinkSigner(signer)
	h := NewStorageHandler(svc, nil)
	if err := h.EnableResumableUploads(svc.TusComposer()); err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	r.Route("/api/projects/{projectId}/storage", func(r chi.Router) { h.Routes(r) })
	r.Group(func(r chi.Router) { h.PublicRoutes(r) })
	// The app route: a project's apps and SDK, with their own sign-in and the bucket's rule.
	apps := NewEndUserStorageHandler(h, endUserVerifierForTest(), &fakeCorsStore{origins: map[string][]string{appProject: {appOrigin}}})
	r.Route("/storage/v1/{projectId}", apps.Routes)
	if _, err := svc.CreateBucket(ctx, "proj1", storagesvc.CreateBucketRequest{Name: "media"}); err != nil {
		t.Fatal(err)
	}
	access := storagesvc.BucketAccess{"authenticated": {Read: storagesvc.ScopeAll, Write: storagesvc.ScopeAll}}
	if _, err := svc.CreateBucket(ctx, appProject, storagesvc.CreateBucketRequest{Name: "files", Access: access}); err != nil {
		t.Fatal(err)
	}
	return r, svc, endpoint
}

func randomBytes(size int, seed int64) []byte {
	buf := make([]byte, size)
	rand.New(rand.NewSource(seed)).Read(buf)
	return buf
}

func linkRequest(t *testing.T, method, link string, body io.Reader) *http.Request {
	t.Helper()
	u, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	return httptest.NewRequest(method, u.RequestURI(), body)
}

// peakHeap samples the live heap while fn runs, in MiB.
func peakHeap(fn func()) float64 {
	var peak atomic.Uint64
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		var m runtime.MemStats
		for {
			select {
			case <-stop:
				return
			case <-time.After(20 * time.Millisecond):
				runtime.ReadMemStats(&m)
				if m.HeapInuse > peak.Load() {
					peak.Store(m.HeapInuse)
				}
			}
		}
	}()
	fn()
	close(stop)
	<-done
	return float64(peak.Load()) / (1 << 20)
}

// A 64 MiB body goes through one upload link into the store, is confirmed, and
// reads back byte for byte, including a range, with the platform holding about
// one part of it in memory at a time.
func TestIntegration_UploadLinkStreamsTheLargestSingleBodyAndReadsBackWithRange(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	r, svc, endpoint := linkIntegrationRig(t, ctx)

	payload := randomBytes(int(storagesvc.MaxOwnHostPutBytes), 1)
	out, err := svc.SignUploadURL(ctx, "proj1", "media", "FREE", storagesvc.UploadURLRequest{Key: "big/one.bin", MimeType: "application/octet-stream", Size: int64(len(payload))})
	if err != nil {
		t.Fatalf("SignUploadURL: %v", err)
	}
	for _, bad := range []string{endpoint, "bkt_", "excalibase-int-links", "localhost", "127.0.0.1"} {
		if strings.Contains(out.URL, bad) {
			t.Fatalf("the upload link shows %q: %s", bad, out.URL)
		}
	}
	req := linkRequest(t, http.MethodPut, out.URL, bytes.NewReader(payload))
	req.Header.Set("Content-Type", out.Headers["Content-Type"])
	w := httptest.NewRecorder()
	heap := peakHeap(func() { r.ServeHTTP(w, req) })
	if w.Code != http.StatusOK {
		t.Fatalf("PUT of %d bytes: %d %s", len(payload), w.Code, w.Body.String())
	}
	t.Logf("peak live heap while streaming a %d MiB body: %.0f MiB (payload and recorder included)", len(payload)>>20, heap)

	if _, err := svc.ConfirmUpload(ctx, "proj1", "media", "FREE", "u", storagesvc.ConfirmUploadRequest{Key: "big/one.bin", UploadID: out.UploadID}); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	readBack(t, r, svc, "proj1", "media", "big/one.bin", payload)
}

// readBack checks a full read and a mid-object range against the bytes sent.
func readBack(t *testing.T, r chi.Router, svc *storagesvc.Service, project, bucket, key string, payload []byte) {
	t.Helper()
	ctx := context.Background()
	dl, err := svc.SignDownloadURL(ctx, project, bucket, key)
	if err != nil {
		t.Fatal(err)
	}
	full := httptest.NewRecorder()
	r.ServeHTTP(full, linkRequest(t, http.MethodGet, dl.URL, nil))
	want := sha256.Sum256(payload)
	got := sha256.Sum256(full.Body.Bytes())
	if full.Code != http.StatusOK || full.Body.Len() != len(payload) || hex.EncodeToString(got[:]) != hex.EncodeToString(want[:]) {
		t.Fatalf("full read: %d, %d bytes of %d, hash match %v", full.Code, full.Body.Len(), len(payload), got == want)
	}
	from, to := len(payload)/2, len(payload)/2+99999
	req := linkRequest(t, http.MethodGet, dl.URL, nil)
	req.Header.Set("Range", "bytes="+strconv.Itoa(from)+"-"+strconv.Itoa(to))
	part := httptest.NewRecorder()
	r.ServeHTTP(part, req)
	wantRange := "bytes " + strconv.Itoa(from) + "-" + strconv.Itoa(to) + "/" + strconv.Itoa(len(payload))
	if part.Code != http.StatusPartialContent || part.Header().Get("Content-Range") != wantRange || !bytes.Equal(part.Body.Bytes(), payload[from:to+1]) {
		t.Fatalf("range read: %d %q (want %q), %d bytes", part.Code, part.Header().Get("Content-Range"), wantRange, part.Body.Len())
	}
	req = linkRequest(t, http.MethodGet, dl.URL, nil)
	req.Header.Set("Range", "bytes="+strconv.Itoa(len(payload)+10)+"-"+strconv.Itoa(len(payload)+20))
	past := httptest.NewRecorder()
	r.ServeHTTP(past, req)
	if past.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("range past the end: %d %s", past.Code, past.Body.String())
	}
	for _, bad := range []string{"bkt_", "excalibase-int-links", "127.0.0.1", "localhost"} {
		if strings.Contains(dl.URL, bad) {
			t.Fatalf("the download link shows %q: %s", bad, dl.URL)
		}
	}
}

// A 200 MB file goes up through Studio's resumable route in 8 MiB requests (as
// each fits the edge's body limit), is recorded when the last part lands, and
// reads back whole and by range through a download link, with the id the
// client held sealed all the way.
func TestIntegration_TwoHundredMegabyteUploadInPartsThenRangedDownload(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	r, svc, _ := linkIntegrationRig(t, ctx)

	payload := randomBytes(200*1024*1024, 2)
	md := strings.Join([]string{"bucket " + b64("media"), "key " + b64("videos/clip.bin"), "filetype " + b64("application/octet-stream")}, ",")
	create := httptest.NewRequest("POST", "/api/projects/proj1/storage/tus", nil)
	create.Header.Set("Tus-Resumable", "1.0.0")
	create.Header.Set("Upload-Length", strconv.Itoa(len(payload)))
	create.Header.Set("Upload-Metadata", md)
	created := httptest.NewRecorder()
	r.ServeHTTP(created, create)
	if created.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", created.Code, created.Body.String())
	}
	location := created.Header().Get("Location")
	_, sealed, _ := strings.Cut(location, "/storage/tus/")
	for _, bad := range []string{"bkt_", "projects/", ".staging", "excalibase-int-links", "+"} {
		if sealed == "" || strings.Contains(sealed, bad) {
			t.Fatalf("the upload's address shows %q: %s", bad, location)
		}
	}
	uploadPath := location[strings.Index(location, "/api/"):]

	const chunk = 8 * 1024 * 1024
	started := time.Now()
	var parts int
	heap := peakHeap(func() {
		for offset := 0; offset < len(payload); offset += chunk {
			end := min(offset+chunk, len(payload))
			patchAt(t, r, uploadPath, offset, payload[offset:end])
			parts++
		}
	})
	t.Logf("200 MiB in %d requests of 8 MiB took %s; peak live heap %.0f MiB (the 200 MiB payload itself is in it)", parts, time.Since(started).Round(time.Second), heap)

	// The object exists only through the recorded row: a head with the sealed id answers as tus does.
	head := httptest.NewRequest("HEAD", uploadPath, nil)
	head.Header.Set("Tus-Resumable", "1.0.0")
	hw := httptest.NewRecorder()
	r.ServeHTTP(hw, head)
	if hw.Header().Get("Upload-Offset") != strconv.Itoa(len(payload)) {
		t.Fatalf("a finished upload reports offset %q", hw.Header().Get("Upload-Offset"))
	}
	obj, err := svc.ListObjects(ctx, "proj1", "media", storagesvc.ListObjectsRequest{Prefix: "videos/clip.bin", Limit: 1})
	if err != nil || len(obj.Objects) != 1 || obj.Objects[0].Size != int64(len(payload)) {
		t.Fatalf("recorded object: %v %+v", err, obj)
	}
	readBack(t, r, svc, "proj1", "media", "videos/clip.bin", payload)
}

// A customer app uploads 200 MiB through its own resumable route in 8 MiB parts,
// signed in as an app user, and the object is recorded under that user, reads
// back whole and by range, and no address the client saw names the store.
func TestIntegration_AppTwoHundredMegabyteResumableUpload(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	r, svc, _ := linkIntegrationRig(t, ctx)

	payload := randomBytes(200*1024*1024, 3)
	do := func(method, path string, headers map[string]string, body []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+aliceToken)
		req.Header.Set("Tus-Resumable", "1.0.0")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	md := "key " + b64("videos/app.bin") + ",filetype " + b64("application/octet-stream")
	created := do("POST", appBucketPath+"/tus", map[string]string{"Upload-Length": strconv.Itoa(len(payload)), "Upload-Metadata": md}, nil)
	if created.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", created.Code, created.Body.String())
	}
	location := created.Header().Get("Location")
	if !strings.HasPrefix(location, testLinkOrigin+appBucketPath+"/tus/") {
		t.Fatalf("Location is not on our own origin and route: %s", location)
	}
	sealed := strings.TrimPrefix(location, testLinkOrigin+appBucketPath+"/tus/")
	for _, bad := range []string{"bkt_", "projects/", ".staging", "excalibase-int-links", "+"} {
		if strings.Contains(sealed, bad) {
			t.Fatalf("the upload's address shows %q: %s", bad, location)
		}
	}
	path := strings.TrimPrefix(location, testLinkOrigin)

	// Another user cannot append to it.
	if w := do("HEAD", path, nil, nil); w.Code != http.StatusOK {
		t.Fatalf("the creator's HEAD: %d", w.Code)
	}
	req := httptest.NewRequest("HEAD", path, nil)
	req.Header.Set("Authorization", "Bearer "+bobToken)
	req.Header.Set("Tus-Resumable", "1.0.0")
	if w := httptest.NewRecorder(); func() bool { r.ServeHTTP(w, req); return w.Code != http.StatusNotFound }() {
		t.Fatal("another user opened the upload")
	}

	const chunk = 8 * 1024 * 1024
	started := time.Now()
	for offset := 0; offset < len(payload); offset += chunk {
		end := min(offset+chunk, len(payload))
		w := do("PATCH", path, map[string]string{"Upload-Offset": strconv.Itoa(offset), "Content-Type": "application/offset+octet-stream"}, payload[offset:end])
		if w.Code != http.StatusNoContent {
			t.Fatalf("PATCH @%d: %d %s", offset, w.Code, w.Body.String())
		}
	}
	t.Logf("200 MiB through the app route in %s", time.Since(started).Round(time.Second))

	listed, err := svc.ListObjects(ctx, appProject, "files", storagesvc.ListObjectsRequest{Prefix: "videos/app.bin", Limit: 1})
	if err != nil || len(listed.Objects) != 1 || listed.Objects[0].Size != int64(len(payload)) || listed.Objects[0].OwnerID != endUserOwnerPrefix+"7" {
		t.Fatalf("recorded object: %v %+v", err, listed)
	}
	readBack(t, r, svc, appProject, "files", "videos/app.bin", payload)
}

// A part larger than the edge's own limit is refused, and a bucket rule
// withdrawn between the create and the last part stops the upload from landing:
// the rule is read at the finish too, not only at the create.
func TestIntegration_AppResumableUploadGuards(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	r, svc, _ := linkIntegrationRig(t, ctx)
	do := func(method, path string, headers map[string]string, body []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+aliceToken)
		req.Header.Set("Tus-Resumable", "1.0.0")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	create := func(name string, size int) string {
		md := "key " + b64(name) + ",filetype " + b64("text/plain")
		w := do("POST", appBucketPath+"/tus", map[string]string{"Upload-Length": strconv.Itoa(size), "Upload-Metadata": md}, nil)
		if w.Code != http.StatusCreated {
			t.Fatalf("create %s: %d %s", name, w.Code, w.Body.String())
		}
		return strings.TrimPrefix(w.Header().Get("Location"), testLinkOrigin)
	}
	patch := func(path string, offset int, body []byte) *httptest.ResponseRecorder {
		return do("PATCH", path, map[string]string{"Upload-Offset": strconv.Itoa(offset), "Content-Type": "application/offset+octet-stream"}, body)
	}

	big := create("too-big-part.bin", 12<<20)
	if w := patch(big, 0, randomBytes(11<<20, 5)); w.Code < 400 {
		t.Fatalf("an 11 MiB part was taken: %d", w.Code)
	}

	path := create("revoked.txt", 10)
	if w := patch(path, 0, []byte("12345")); w.Code != http.StatusNoContent {
		t.Fatalf("first part: %d %s", w.Code, w.Body.String())
	}
	readOnly := storagesvc.BucketAccess{"authenticated": {Read: storagesvc.ScopeAll}}
	if _, err := svc.UpdateBucketAccess(ctx, appProject, "files", readOnly); err != nil {
		t.Fatal(err)
	}
	if w := patch(path, 5, []byte("67890")); w.Code != http.StatusForbidden {
		t.Fatalf("the last part after the rule was withdrawn: %d %s", w.Code, w.Body.String())
	}
	listed, err := svc.ListObjects(ctx, appProject, "files", storagesvc.ListObjectsRequest{Prefix: "revoked.txt", Limit: 1})
	if err != nil || len(listed.Objects) != 0 {
		t.Fatalf("an upload the rule no longer allowed was recorded: %v %+v", err, listed)
	}
}
