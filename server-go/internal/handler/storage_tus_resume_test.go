package handler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storagesvc"
	"github.com/excalibase/provisioning-poc/internal/storagesvc/strictstoretest"
	"github.com/go-chi/chi/v5"
)

const mib = 1 << 20

// resumeRig is pods of the platform sharing one object store and one catalogue,
// each running the production resumable store over a store as strict as the
// real one about part sizes.
type resumeRig struct {
	t     *testing.T
	store *strictstoretest.Store
	cat   *inMemoryBucketStoreForTest
	pods  []chi.Router
	svcs  []*storagesvc.Service
	next  int
}

func newResumeRig(t *testing.T, pods int) *resumeRig {
	t.Helper()
	rig := &resumeRig{t: t, store: strictstoretest.Start(t), cat: newInMemoryBucketStoreForTest()}
	shared := newLeasingStore(rig.cat)
	for range pods {
		r2, err := storagesvc.NewR2Client(storagesvc.R2Config{
			AccessKeyID: "test", SecretAccessKey: "test", Region: "us-east-1", Endpoint: rig.store.URL, Bucket: "platform",
		})
		if err != nil {
			t.Fatalf("r2 client: %v", err)
		}
		svc := storagesvc.NewService(shared, r2, nil)
		signer, err := storagesvc.NewLinkSigner(testLinkOrigin, []byte("0123456789abcdef0123456789abcdef"))
		if err != nil {
			t.Fatalf("link signer: %v", err)
		}
		svc.SetLinkSigner(signer)
		h := NewStorageHandler(svc, nil)
		if err := h.EnableResumableUploads(svc.TusComposer()); err != nil {
			t.Fatalf("enable resumable uploads: %v", err)
		}
		r := chi.NewRouter()
		r.Route("/api/projects/{projectId}/storage", func(r chi.Router) { h.Routes(r) })
		rig.pods = append(rig.pods, r)
		rig.svcs = append(rig.svcs, svc)
	}
	_ = rig.cat.CreateBucket(context.Background(), &storagesvc.Bucket{ID: "b1", ProjectID: "proj1", Name: "media"})
	return rig
}

// serve sends a request to the pods in turn.
func (g *resumeRig) serve(req *http.Request) *httptest.ResponseRecorder {
	pod := g.pods[g.next%len(g.pods)]
	g.next++
	w := httptest.NewRecorder()
	req.Header.Set("Tus-Resumable", "1.0.0")
	pod.ServeHTTP(w, req)
	return w
}

func (g *resumeRig) create(key string, size int) string {
	g.t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/projects/proj1/storage/tus", nil)
	req.Header.Set("Upload-Length", strconv.Itoa(size))
	req.Header.Set("Upload-Metadata", "bucket "+b64("media")+",key "+b64(key)+",filetype "+b64("application/octet-stream"))
	w := g.serve(req)
	if w.Code != http.StatusCreated {
		g.t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	location := w.Header().Get("Location")
	return location[strings.Index(location, "/api/"):]
}

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

// cutBody is a connection that drops after n bytes.
type cutBody struct{ r io.Reader }

func (c cutBody) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

// patch sends chunk at offset; drop >= 0 cuts the connection after that many bytes.
func (g *resumeRig) patch(path string, offset int, chunk []byte, drop int) *httptest.ResponseRecorder {
	var body io.Reader = bytes.NewReader(chunk)
	if drop >= 0 {
		body = cutBody{bytes.NewReader(chunk[:drop])}
	}
	req := httptest.NewRequest(http.MethodPatch, path, body)
	req.ContentLength = int64(len(chunk))
	req.Header.Set("Content-Type", "application/offset+octet-stream")
	req.Header.Set("Upload-Offset", strconv.Itoa(offset))
	return g.serve(req)
}

func (g *resumeRig) head(path string) (int, int) {
	w := g.serve(httptest.NewRequest(http.MethodHead, path, nil))
	offset, err := strconv.Atoi(w.Header().Get("Upload-Offset"))
	if err != nil {
		offset = -1
	}
	return w.Code, offset
}

// plan says how large the i-th PATCH is and where, if anywhere, it is cut.
type plan func(i, offset int) (size, drop int)

// upload runs a client the way a tus client does: after anything but a 204 it
// asks where the server is and goes on from there.
func (g *resumeRig) upload(key string, data []byte, next plan) {
	g.t.Helper()
	path := g.create(key, len(data))
	offset := 0
	for i := 0; offset < len(data); i++ {
		if i > 400 {
			g.t.Fatalf("no progress: offset %d of %d", offset, len(data))
		}
		size, drop := next(i, offset)
		size = min(size, len(data)-offset)
		if drop >= size {
			drop = -1
		}
		w := g.patch(path, offset, data[offset:offset+size], drop)
		if w.Code == http.StatusNoContent && drop < 0 {
			offset, _ = strconv.Atoi(w.Header().Get("Upload-Offset"))
			continue
		}
		code, held := g.head(path)
		if code != http.StatusOK {
			g.t.Fatalf("patch %d at %d answered %d %s, then HEAD %d", i, offset, w.Code, w.Body, code)
		}
		offset = held
	}
	if code, held := g.head(path); code != http.StatusOK || held != len(data) {
		g.t.Fatalf("finished upload reads %d offset %d, want 200 %d", code, held, len(data))
	}
	g.mustHold(key, data)
}

func (g *resumeRig) mustHold(key string, data []byte) {
	g.t.Helper()
	got, ok := g.store.Object("projects/proj1/buckets/b1/" + key)
	if !ok {
		g.t.Fatalf("%s is not stored (keys: %v)", key, g.store.Keys())
	}
	if sha256.Sum256(got) != sha256.Sum256(data) {
		g.t.Fatalf("%s differs: %d bytes stored, %d sent", key, len(got), len(data))
	}
	if o, err := g.cat.GetObject(context.Background(), "b1", key); err != nil || o == nil || o.Size != int64(len(data)) {
		g.t.Fatalf("%s is stored but not recorded: %v %+v", key, err, o)
	}
	if n := g.store.OpenUploads(); n != 0 {
		g.t.Fatalf("%d multipart uploads left open", n)
	}
}

func payload(n int) []byte {
	data := make([]byte, n)
	source := rand.NewChaCha8([32]byte{byte(n), byte(n >> 8), byte(n >> 16)})
	_, _ = source.Read(data)
	return data
}

func steady(size int) plan { return func(int, int) (int, int) { return size, -1 } }

func dropOnce(size, at, after int) plan {
	return func(i, _ int) (int, int) {
		if i == at {
			return size, after
		}
		return size, -1
	}
}

func TestTusResume_UninterruptedUpload(t *testing.T) {
	for _, size := range []int{1, 5 * mib, 8 * mib, 8*mib + 1, 16 * mib, 40_000_000} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			g := newResumeRig(t, 2)
			g.upload("f.bin", payload(size), steady(8*mib))
		})
	}
}

// The staging failure: 40 MB in 8 MiB PATCHes, cut inside part 3.
func TestTusResume_DropInsideThePartSeenOnStaging(t *testing.T) {
	g := newResumeRig(t, 2)
	g.upload("drop40.bin", payload(40_000_000), dropOnce(8*mib, 2, 518039))
}

// A cut at a random byte of every PATCH position in turn, first and last included.
func TestTusResume_DropInEveryPartPosition(t *testing.T) {
	data := payload(20 * mib) // parts 0, 1 and a short last one
	random := rand.New(rand.NewPCG(1076, 1))
	for at := range 3 {
		size := min(8*mib, len(data)-at*8*mib)
		for _, after := range []int{0, 1, 1 + random.IntN(size-2), size - 1} {
			t.Run(strconv.Itoa(at)+"-"+strconv.Itoa(after), func(t *testing.T) {
				newResumeRig(t, 2).upload("f.bin", data, dropOnce(8*mib, at, after))
			})
		}
	}
}

// A cut that lands the offset exactly on a part boundary and right beside one.
func TestTusResume_DropOnAndBesideABoundary(t *testing.T) {
	data := payload(24 * mib)
	for _, held := range []int{5*mib - 1, 5 * mib, 5*mib + 1, 8*mib - 1, 8 * mib, 8*mib + 1, 16 * mib} {
		t.Run(strconv.Itoa(held), func(t *testing.T) {
			first := true
			newResumeRig(t, 2).upload("f.bin", data, func(_, offset int) (int, int) {
				if first && offset+9*mib >= held {
					first = false
					return 9 * mib, held - offset
				}
				return 3 * mib, -1
			})
		})
	}
}

func TestTusResume_AnyChunkSizeChangedHalfway(t *testing.T) {
	data := payload(18 * mib)
	sizes := map[string]plan{
		"1 byte then 8 MiB": func(i, _ int) (int, int) {
			if i < 40 {
				return 1, -1
			}
			return 8 * mib, -1
		},
		"64 KiB then 7 MiB": func(i, _ int) (int, int) {
			if i < 40 {
				return 64 << 10, -1
			}
			return 7 * mib, -1
		},
		"6 MiB then 5 MiB": func(i, _ int) (int, int) {
			if i < 1 {
				return 6 * mib, -1
			}
			return 5 * mib, -1
		},
		"10 MiB then 3 MiB": func(i, _ int) (int, int) {
			if i < 2 {
				return 10 * mib, -1
			}
			return 3 * mib, -1
		},
	}
	for name, next := range sizes {
		t.Run(name, func(t *testing.T) { newResumeRig(t, 2).upload("f.bin", data, next) })
	}
}

// Random chunk sizes from 1 byte to 64 MiB, a third of the PATCHes cut.
func TestTusResume_RandomChunksAndDrops(t *testing.T) {
	data := payload(17 * mib)
	for seed := range 6 {
		t.Run(strconv.Itoa(seed), func(t *testing.T) {
			random := rand.New(rand.NewPCG(uint64(seed), 1076))
			newResumeRig(t, 2).upload("f.bin", data, func(int, int) (int, int) {
				size := 1 + random.IntN(1<<(10+random.IntN(17)))
				if random.IntN(3) == 0 {
					return size, random.IntN(size)
				}
				return size, -1
			})
		})
	}
}

// The edge and the route take 10 MiB a request; a client that sends 64 MiB still finishes.
func TestTusResume_A64MiBChunkIsTakenInSteps(t *testing.T) {
	newResumeRig(t, 2).upload("f.bin", payload(70*mib), steady(64*mib))
}

func TestTusResume_FailedCompletionNeverReadsAsComplete(t *testing.T) {
	for _, operation := range []string{strictstoretest.Complete, strictstoretest.CopyObject} {
		t.Run(operation, func(t *testing.T) { failedCompletion(t, operation) })
	}
}

func failedCompletion(t *testing.T, operation string) {
	g := newResumeRig(t, 2)
	data := payload(12 * mib)
	path := g.create("f.bin", len(data))
	if w := g.patch(path, 0, data[:8*mib], -1); w.Code != http.StatusNoContent {
		t.Fatalf("first patch: %d %s", w.Code, w.Body)
	}
	g.store.Fail(operation, 3)
	if w := g.patch(path, 8*mib, data[8*mib:], -1); w.Code < 500 {
		t.Fatalf("patch with %s failing: %d %s", operation, w.Code, w.Body)
	}
	// Still failing: neither question may say the upload is complete.
	if code, held := g.head(path); code == http.StatusOK && held == len(data) {
		t.Fatalf("HEAD says complete after a failed %s", operation)
	}
	if w := g.patch(path, len(data), nil, -1); w.Code == http.StatusNoContent {
		t.Fatalf("empty PATCH at the end says complete after a failed %s", operation)
	}
	// The fault is gone: asking finishes the upload.
	if code, held := g.head(path); code != http.StatusOK || held != len(data) {
		t.Fatalf("HEAD after recovery: %d offset %d", code, held)
	}
	g.mustHold("f.bin", data)
}

// A lost part must not leave a hole: the offset only counts what follows on.
func TestTusResume_PartStoreFailureLeavesNoHole(t *testing.T) {
	for _, operation := range []string{strictstoretest.UploadPart, strictstoretest.PutObject, strictstoretest.ListParts} {
		for failing := 1; failing <= 4; failing++ {
			t.Run(operation+strconv.Itoa(failing), func(t *testing.T) {
				g := newResumeRig(t, 2)
				data := payload(30 * mib)
				g.upload("f.bin", data, func(i, _ int) (int, int) {
					if i == 1 {
						g.store.Fail(operation, 1)
					}
					if i == failing {
						g.store.Fail(operation, 1)
					}
					return []int{7 * mib, 10 * mib}[min(i, 1)], -1
				})
			})
		}
	}
}

// openUpload creates an upload and puts parts in the store as given, the way the
// earlier release cut them. It returns the upload's path.
func openUpload(g *resumeRig, data []byte, parts ...int) string {
	g.t.Helper()
	path := g.create("f.bin", len(data))
	for _, key := range g.store.Keys() {
		storeKey, found := strings.CutSuffix(key, ".info")
		if !found {
			continue
		}
		held := 0
		for i, size := range parts {
			g.store.PutRawPart(storeKey, i+1, data[held:held+size])
			held += size
		}
		return path
	}
	g.t.Fatal("no upload state")
	return ""
}

// An upload open when the new release arrived, with equal parts of another size.
func TestTusResume_EarlierUploadWithEqualPartsFinishes(t *testing.T) {
	g := newResumeRig(t, 2)
	data := payload(20 * mib)
	path := openUpload(g, data, 6*mib)
	for offset := 6 * mib; offset < len(data); {
		w := g.patch(path, offset, data[offset:min(offset+8*mib, len(data))], -1)
		if w.Code != http.StatusNoContent {
			t.Fatalf("patch: %d %s", w.Code, w.Body)
		}
		offset, _ = strconv.Atoi(w.Header().Get("Upload-Offset"))
	}
	g.mustHold("f.bin", data)
}

// One the earlier release already cut unevenly ends with a clear answer.
func TestTusResume_EarlierUploadWithUnevenPartsEndsClearly(t *testing.T) {
	for name, parts := range map[string][]int{
		"unfinished":       {8 * mib, 8*mib + 518039},
		"every byte there": {8 * mib, 6 * mib, 6 * mib},
	} {
		t.Run(name, func(t *testing.T) {
			g := newResumeRig(t, 2)
			path := openUpload(g, payload(20*mib), parts...)
			if code, _ := g.head(path); code != http.StatusGone {
				t.Fatalf("HEAD: %d, want 410", code)
			}
			if code, _ := g.head(path); code != http.StatusNotFound {
				t.Fatalf("second HEAD: %d, want 404", code)
			}
			if n := g.store.OpenUploads(); n != 0 {
				t.Fatalf("%d uploads still hold parts", n)
			}
		})
	}
}

// A transient fault reading the state is not a verdict on the upload.
func TestTusResume_UnreadableStateDoesNotEndTheUpload(t *testing.T) {
	g := newResumeRig(t, 1)
	data := payload(12 * mib)
	path := g.create("f.bin", len(data))
	g.patch(path, 0, data[:8*mib], -1)
	g.store.Fail(strictstoretest.ListParts, 1)
	if code, _ := g.head(path); code < 500 {
		t.Fatalf("HEAD with the store failing: %d", code)
	}
	if code, held := g.head(path); code != http.StatusOK || held != 8*mib {
		t.Fatalf("HEAD after: %d offset %d", code, held)
	}
}

// A slow upload finishes hours after it began.
func TestTusResume_UploadOlderThanTheConfirmWindowFinishes(t *testing.T) {
	g := newResumeRig(t, 1)
	g.store.SetClock(func() time.Time { return time.Now().Add(-3 * time.Hour) })
	g.upload("slow.bin", payload(12*mib), steady(8*mib))
}
