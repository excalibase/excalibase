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
	if _, err := svc.CreateBucket(ctx, "proj1", storagesvc.CreateBucketRequest{Name: "media"}); err != nil {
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
	readBack(t, r, svc, "big/one.bin", payload)
}

// readBack checks a full read and a mid-object range against the bytes sent.
func readBack(t *testing.T, r chi.Router, svc *storagesvc.Service, key string, payload []byte) {
	t.Helper()
	ctx := context.Background()
	dl, err := svc.SignDownloadURL(ctx, "proj1", "media", key)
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
	readBack(t, r, svc, "videos/clip.bin", payload)
}
