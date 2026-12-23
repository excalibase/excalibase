package handler

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storagesvc"
	"github.com/excalibase/provisioning-poc/internal/storagesvc/strictstoretest"
)

// heldBody sends its first half, then waits to be let go.
type heldBody struct {
	first, rest io.Reader
	reached     chan struct{}
	release     chan struct{}
	waited      bool
}

func (b *heldBody) Read(p []byte) (int, error) {
	if n, err := b.first.Read(p); err != io.EOF {
		return n, err
	}
	if !b.waited {
		b.waited = true
		close(b.reached)
		<-b.release
	}
	return b.rest.Read(p)
}

// A second PATCH for an upload another pod is writing is refused, and the
// first one is not disturbed.
func TestTusResume_SecondPatchOnAnotherPodIsRefused(t *testing.T) {
	g := newResumeRig(t, 2)
	data := payload(9 * mib)
	path := g.create("f.bin", len(data))

	body := &heldBody{
		first: bytes.NewReader(data[:4*mib]), rest: bytes.NewReader(data[4*mib : 8*mib]),
		reached: make(chan struct{}), release: make(chan struct{}),
	}
	req := httptest.NewRequest(http.MethodPatch, path, body)
	req.ContentLength = 8 * mib
	req.Header.Set("Tus-Resumable", "1.0.0")
	req.Header.Set("Content-Type", "application/offset+octet-stream")
	req.Header.Set("Upload-Offset", "0")
	first := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		g.pods[0].ServeHTTP(first, req)
	}()
	<-body.reached

	second := httptest.NewRequest(http.MethodPatch, path, bytes.NewReader(data[:mib]))
	ctx, cancel := context.WithTimeout(second.Context(), time.Second)
	defer cancel()
	second = second.WithContext(ctx)
	second.Header.Set("Tus-Resumable", "1.0.0")
	second.Header.Set("Content-Type", "application/offset+octet-stream")
	second.Header.Set("Upload-Offset", "0")
	refused := httptest.NewRecorder()
	g.pods[1].ServeHTTP(refused, second)
	if refused.Code < 400 {
		t.Fatalf("the second PATCH was taken: %d", refused.Code)
	}

	close(body.release)
	<-done
	if first.Code != http.StatusNoContent {
		t.Fatalf("first PATCH: %d %s", first.Code, first.Body)
	}
	if w := g.patch(path, 8*mib, data[8*mib:], -1); w.Code != http.StatusNoContent {
		t.Fatalf("last PATCH: %d %s", w.Code, w.Body)
	}
	g.mustHold("f.bin", data)
}

// A refusal that will not change ends the upload: it never reads as complete.
func TestTusResume_RefusedAtTheEndIsGone(t *testing.T) {
	g := newResumeRig(t, 2)
	data := payload(9 * mib)
	path := g.create("f.bin", len(data))
	g.patch(path, 0, data[:8*mib], -1)
	_ = g.cat.DeleteBucket(context.Background(), "proj1", "media")
	_ = g.cat.CreateBucket(context.Background(), &storagesvc.Bucket{ID: "b1", ProjectID: "proj1", Name: "media", FileSize: mib})

	w := g.patch(path, 8*mib, data[8*mib:], -1)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "size limit") {
		t.Fatalf("over the bucket's limit: %d %s", w.Code, w.Body)
	}
	if code, _ := g.head(path); code != http.StatusNotFound {
		t.Fatalf("HEAD after the refusal: %d", code)
	}
	if n := g.store.OpenUploads(); n != 0 || len(g.store.Keys()) != 0 {
		t.Fatalf("left behind: %d uploads, %v", n, g.store.Keys())
	}
}

// The joined bytes are gone (collected, or an upload saved by the earlier
// release, which kept no note): the client is told to start again.
func TestTusResume_JoinedBytesGoneIsAClearFinalAnswer(t *testing.T) {
	g := newResumeRig(t, 1)
	data := payload(9 * mib)
	path := g.create("f.bin", len(data))
	g.patch(path, 0, data[:8*mib], -1)
	g.store.Fail(strictstoretest.CopyObject, 1)
	g.patch(path, 8*mib, data[8*mib:], -1)
	for _, key := range g.store.Keys() {
		if !strings.HasSuffix(key, ".info") {
			g.store.Remove(key)
		}
	}
	if code, _ := g.head(path); code != http.StatusGone {
		t.Fatalf("HEAD: %d, want 410", code)
	}
}

// A client cannot mark its own upload as saved.
func TestTusResume_ClientCannotClaimRecorded(t *testing.T) {
	g := newResumeRig(t, 1)
	data := payload(9 * mib)
	req := httptest.NewRequest(http.MethodPost, "/api/projects/proj1/storage/tus", nil)
	req.Header.Set("Upload-Length", strconv.Itoa(len(data)))
	req.Header.Set("Upload-Metadata", "bucket "+b64("media")+",key "+b64("f.bin")+",filetype "+b64("application/octet-stream")+",excalibaseRecorded "+b64("1"))
	w := g.serve(req)
	path := w.Header().Get("Location")
	path = path[strings.Index(path, "/api/"):]
	g.patch(path, 0, data[:8*mib], -1)
	g.store.Fail(strictstoretest.Complete, 2)
	g.patch(path, 8*mib, data[8*mib:], -1)
	if code, _ := g.head(path); code == http.StatusOK {
		t.Fatalf("HEAD says complete on the client's own mark")
	}
}

// DELETE still ends an upload and its parts.
func TestTusResume_DeleteLeavesNothing(t *testing.T) {
	g := newResumeRig(t, 2)
	data := payload(9 * mib)
	path := g.create("f.bin", len(data))
	g.patch(path, 0, data[:8*mib+1000], -1)
	if w := g.serve(httptest.NewRequest(http.MethodDelete, path, nil)); w.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
	if n := g.store.OpenUploads(); n != 0 || len(g.store.Keys()) != 0 {
		t.Fatalf("left behind: %d uploads, %v", n, g.store.Keys())
	}
}

// The reaper leaves a resumable upload alone for as long as a multipart upload
// may stay open, and then removes its state and its parts.
func TestTusResume_ReaperKeepsAYoungUploadAndEndsAnOldOne(t *testing.T) {
	g := newResumeRig(t, 1)
	data := payload(20 * mib)
	path := g.create("f.bin", len(data))
	g.patch(path, 0, data[:8*mib+1000], -1)
	before := len(g.store.Keys())
	reap := func(age time.Duration) {
		t.Helper()
		report, err := g.svcs[0].ReapUnconfirmedUploads(context.Background(), time.Hour, time.Now().Add(age))
		if err != nil || len(report.Failed) != 0 {
			t.Fatalf("reap: %v %v", err, report.Failed)
		}
	}
	reap(3 * time.Hour)
	if len(g.store.Keys()) != before || g.store.OpenUploads() != 1 {
		t.Fatalf("a 3 hour old upload was touched: %v", g.store.Keys())
	}
	if code, held := g.head(path); code != http.StatusOK || held != 8*mib+1000 {
		t.Fatalf("HEAD: %d offset %d", code, held)
	}
	reap(26 * time.Hour)
	if len(g.store.Keys()) != 0 || g.store.OpenUploads() != 0 {
		t.Fatalf("left behind: %d uploads, %v", g.store.OpenUploads(), g.store.Keys())
	}
}
