package storagesvc

import (
	"bytes"
	"context"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"testing"

	tusd "github.com/tus/tusd/v2/pkg/handler"

	"github.com/excalibase/provisioning-poc/internal/storagesvc/strictstoretest"
)

const uploadKey = "projects/p/buckets/b/file"

type uploadRig struct {
	t        *testing.T
	store    *strictstoretest.Store
	composer *tusd.StoreComposer
}

func newUploadRig(t *testing.T) uploadRig {
	t.Helper()
	store := strictstoretest.Start(t)
	r2, err := NewR2Client(R2Config{AccessKeyID: "test", SecretAccessKey: "test", Endpoint: store.URL, Bucket: "platform"})
	if err != nil {
		t.Fatal(err)
	}
	return uploadRig{t: t, store: store, composer: NewService(nil, r2, nil).TusComposer()}
}

func (r uploadRig) create(size int) (tusd.Upload, string) {
	r.t.Helper()
	upload, err := r.composer.Core.NewUpload(context.Background(), tusd.FileInfo{ID: uploadKey, Size: int64(size), MetaData: tusd.MetaData{}})
	if err != nil {
		r.t.Fatal(err)
	}
	info, err := upload.GetInfo(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	return upload, info.ID
}

// send writes data as one request would, on a fresh handle as another replica holds it.
func (r uploadRig) send(id string, offset int, data []byte) {
	r.t.Helper()
	upload, err := r.composer.Core.GetUpload(context.Background(), id)
	if err != nil {
		r.t.Fatal(err)
	}
	n, err := upload.WriteChunk(context.Background(), int64(offset), bytes.NewReader(data))
	if err != nil || n != int64(len(data)) {
		r.t.Fatalf("wrote %d of %d: %v", n, len(data), err)
	}
}

func progress(t *testing.T, upload tusd.Upload, want UploadProgress) {
	t.Helper()
	got, _, err := ResumableProgress(context.Background(), upload)
	if err != nil || got != want {
		t.Fatalf("progress = %v (%v), want %v", got, err, want)
	}
}

func randomBytes(n int) []byte {
	data := make([]byte, n)
	for i := range data {
		data[i] = byte(rand.IntN(256))
	}
	return data
}

// Requests of any size end in parts of one size, which the object store joins (EXC-1076).
func TestResumableStoreJoinsUnevenRequests(t *testing.T) {
	rig, ctx := newUploadRig(t), context.Background()
	data := randomBytes(int(resumablePartSize)*2 + 100)
	upload, id := rig.create(len(data))
	progress(t, upload, UploadOpen)
	for offset, size := 0, 3<<20; offset < len(data); offset += size {
		rig.send(id, offset, data[offset:min(offset+size, len(data))])
	}
	progress(t, upload, UploadHeld)
	if err := upload.FinishUpload(ctx); err != nil {
		t.Fatal(err)
	}
	if got, ok := rig.store.Object(uploadKey); !ok || !bytes.Equal(got, data) {
		t.Fatalf("object holds %d bytes, want %d", len(got), len(data))
	}
	progress(t, upload, UploadHeld)
	if err := MarkResumableRecorded(ctx, upload); err != nil {
		t.Fatal(err)
	}
	progress(t, upload, UploadRecorded)

	reader, err := upload.GetReader(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if read, _ := io.ReadAll(reader); !bytes.Equal(read, data) {
		t.Fatalf("read back %d bytes", len(read))
	}
	w := httptest.NewRecorder()
	served := rig.composer.ContentServer.AsServableUpload(upload)
	if err := served.ServeContent(ctx, w, httptest.NewRequest(http.MethodGet, "/", nil)); err != nil || w.Body.Len() != len(data) {
		t.Fatalf("served %d bytes: %v", w.Body.Len(), err)
	}
}

// Parts of two sizes, as an earlier release left them, are never joined.
func TestResumableStoreCallsUnevenPartsUnjoinable(t *testing.T) {
	rig := newUploadRig(t)
	upload, id := rig.create(int(resumablePartSize) * 3)
	rig.send(id, 0, randomBytes(int(resumablePartSize)*2))
	rig.store.PutRawPart(uploadKey, 2, randomBytes(int(s3MinPartBytes)))
	progress(t, upload, UploadUnjoinable)
}

func TestResumableStoreDeclaresALengthAndTerminates(t *testing.T) {
	rig, ctx := newUploadRig(t), context.Background()
	created, err := rig.composer.Core.NewUpload(ctx, tusd.FileInfo{ID: uploadKey, SizeIsDeferred: true, MetaData: tusd.MetaData{}})
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.composer.LengthDeferrer.AsLengthDeclarableUpload(created).DeclareLength(ctx, 10); err != nil {
		t.Fatal(err)
	}
	if info, err := created.GetInfo(ctx); err != nil || info.Size != 10 || info.SizeIsDeferred {
		t.Fatalf("info = %+v, %v", info, err)
	}
	if err := rig.composer.Terminater.AsTerminatableUpload(created).Terminate(ctx); err != nil {
		t.Fatal(err)
	}
	if rig.store.OpenUploads() != 0 {
		t.Fatal("the terminated upload still holds parts")
	}
}

// A store that cannot list the parts is an error, never an upload read as finished or unjoinable.
func TestResumableStoreReportsAListingFailure(t *testing.T) {
	rig := newUploadRig(t)
	upload, _ := rig.create(10)
	rig.store.Fail(strictstoretest.ListParts, 100)
	if _, _, err := ResumableProgress(context.Background(), upload); err == nil {
		t.Fatal("the failure was swallowed")
	}
	if err := upload.FinishUpload(context.Background()); err == nil {
		t.Fatal("finished without knowing the parts")
	}
}

func TestResumableStoreRefusesAnIDWithNoUpload(t *testing.T) {
	rig, ctx := newUploadRig(t), context.Background()
	upload, err := rig.composer.Core.GetUpload(ctx, "no-multipart-id")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ResumableProgress(ctx, upload); err == nil {
		t.Fatal("an id that names no upload was read")
	}
	if _, err := upload.WriteChunk(ctx, 0, bytes.NewReader([]byte("x"))); err == nil {
		t.Fatal("bytes were taken for an id that names no upload")
	}
}

func TestForgetRecordedMark(t *testing.T) {
	metadata := tusd.MetaData{recordedKey: "1", "bucket": "b"}
	ForgetRecordedMark(metadata)
	if len(metadata) != 1 {
		t.Fatalf("metadata = %v", metadata)
	}
}
