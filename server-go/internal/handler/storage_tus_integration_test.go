//go:build integration

package handler

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awscreds "github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/excalibase/provisioning-poc/internal/storagesvc"
	"github.com/go-chi/chi/v5"
	testcontainers "github.com/testcontainers/testcontainers-go"
	tclocalstack "github.com/testcontainers/testcontainers-go/modules/localstack"
)

// TestTus_ResumableMultipartUpload_LandsObjectAndMetadata exercises the whole
// resumable path against a real S3 backend (LocalStack): a multi-part upload
// driven in two PATCH requests lands the object at the canonical R2 key layout
// AND records the metadata row, so it is indistinguishable from a presigned
// upload on list/download. Gated behind the `integration` build tag.
func TestTus_ResumableMultipartUpload_LandsObjectAndMetadata(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	const platformBucket = "excalibase-int"
	s3Client, endpoint := startLocalStackS3(ctx, t, platformBucket)

	// Bucket store + service backed by an R2 client pointed at LocalStack.
	store := newInMemoryBucketStoreForTest()
	r2, err := storagesvc.NewR2Client(storagesvc.R2Config{
		AccessKeyID: "test", SecretAccessKey: "test", Region: "us-east-1",
		Endpoint: endpoint, Bucket: platformBucket,
	})
	if err != nil {
		t.Fatalf("r2 client: %v", err)
	}
	svc := storagesvc.NewService(store, r2, nil)
	signer, err := storagesvc.NewLinkSigner(testLinkOrigin, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("link signer: %v", err)
	}
	svc.SetLinkSigner(signer)
	h := NewStorageHandler(svc, nil)

	if err := h.EnableResumableUploads(svc.TusComposer()); err != nil {
		t.Fatalf("enable resumable uploads: %v", err)
	}

	// A logical bucket must exist for the pre-create validation to pass.
	_ = store.CreateBucket(ctx, &storagesvc.Bucket{ID: "b1", ProjectID: "proj1", Name: "media"})

	r := chi.NewRouter()
	r.Route("/api/projects/{projectId}/storage", func(r chi.Router) { h.Routes(r) })

	payload := make([]byte, 20*mib)
	if _, err := rand.Read(payload); err != nil {
		t.Fatalf("rand: %v", err)
	}

	// 1) Create the upload.
	md := strings.Join([]string{
		"bucket " + b64("media"),
		"key " + b64("clips/big.bin"),
		"filetype " + b64("application/octet-stream"),
	}, ",")
	createReq := httptest.NewRequest("POST", "/api/projects/proj1/storage/tus", nil)
	createReq.Header.Set("Tus-Resumable", "1.0.0")
	createReq.Header.Set("Upload-Length", strconv.Itoa(len(payload)))
	createReq.Header.Set("Upload-Metadata", md)
	createResp := httptest.NewRecorder()
	r.ServeHTTP(createResp, createReq)
	if createResp.Code != http.StatusCreated {
		t.Fatalf("create: got %d body=%s", createResp.Code, createResp.Body.String())
	}
	location := createResp.Header().Get("Location")
	if location == "" {
		t.Fatal("create: missing Location header")
	}
	// Location must route back under the project-scoped mount.
	uploadPath := location[strings.Index(location, "/api/"):]
	if !strings.HasPrefix(uploadPath, "/api/projects/proj1/storage/tus/") {
		t.Fatalf("Location not under mount path: %s", location)
	}

	// 2) Upload in PATCH requests, one cut inside its part, and resume from the
	// offset the server reports, which is off every part boundary.
	patchAt(t, r, uploadPath, 0, payload[:8*mib])
	cut := httptest.NewRequest(http.MethodPatch, uploadPath, cutBody{bytes.NewReader(payload[8*mib : 8*mib+518039])})
	cut.ContentLength = 8 * mib
	cut.Header.Set("Tus-Resumable", "1.0.0")
	cut.Header.Set("Content-Type", "application/offset+octet-stream")
	cut.Header.Set("Upload-Offset", strconv.Itoa(8*mib))
	r.ServeHTTP(httptest.NewRecorder(), cut)
	ask := httptest.NewRequest(http.MethodHead, uploadPath, nil)
	ask.Header.Set("Tus-Resumable", "1.0.0")
	asked := httptest.NewRecorder()
	r.ServeHTTP(asked, ask)
	offset, err := strconv.Atoi(asked.Header().Get("Upload-Offset"))
	if err != nil || offset != 8*mib+518039 {
		t.Fatalf("HEAD after the cut: %d offset %q", asked.Code, asked.Header().Get("Upload-Offset"))
	}
	for offset < len(payload) {
		end := min(offset+8*mib, len(payload))
		patchAt(t, r, uploadPath, offset, payload[offset:end])
		offset = end
	}

	// 3) Object present in S3 at the canonical key.
	// Keys are namespaced by the bucket id, not its name.
	const wantKey = "projects/proj1/buckets/b1/clips/big.bin"
	head, err := s3Client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(platformBucket), Key: aws.String(wantKey),
	})
	if err != nil {
		t.Fatalf("HeadObject %s: %v", wantKey, err)
	}
	if head.ContentLength == nil || *head.ContentLength != int64(len(payload)) {
		t.Fatalf("S3 object size = %v, want %d", head.ContentLength, len(payload))
	}

	stored, err := s3Client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(platformBucket), Key: aws.String(wantKey)})
	if err != nil {
		t.Fatalf("GetObject %s: %v", wantKey, err)
	}
	defer stored.Body.Close()
	if got, err := io.ReadAll(stored.Body); err != nil || sha256.Sum256(got) != sha256.Sum256(payload) {
		t.Fatalf("the stored bytes differ: %v", err)
	}

	// 4) Metadata row recorded (completion hook), same shape as ConfirmUpload.
	obj, err := store.GetObject(ctx, "b1", "clips/big.bin")
	if err != nil {
		t.Fatalf("GetObject: %v", err)
	}
	if obj == nil {
		t.Fatal("expected metadata row after completion, got nil")
	}
	if obj.Size != int64(len(payload)) {
		t.Errorf("metadata size = %d, want %d", obj.Size, len(payload))
	}
}

func patchAt(t *testing.T, r chi.Router, path string, offset int, chunk []byte) {
	t.Helper()
	req := httptest.NewRequest("PATCH", path, bytes.NewReader(chunk))
	req.Header.Set("Tus-Resumable", "1.0.0")
	req.Header.Set("Content-Type", "application/offset+octet-stream")
	req.Header.Set("Upload-Offset", strconv.Itoa(offset))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("PATCH @%d: got %d body=%s", offset, w.Code, w.Body.String())
	}
}

func startLocalStackS3(ctx context.Context, t *testing.T, bucket string) (*s3.Client, string) {
	t.Helper()
	if err := imagepull.EnsureLocal(ctx, testimages.Localstack37); err != nil {
		t.Fatal(err)
	}
	lsC, err := containerstart.Start(ctx, func() (*tclocalstack.LocalStackContainer, error) {
		return tclocalstack.Run(ctx, testimages.Localstack37,
			testcontainers.WithEnv(map[string]string{"SERVICES": "s3"}))
	}, containerstart.Terminate)
	if err != nil {
		t.Fatalf("start localstack: %v", err)
	}
	t.Cleanup(func() { _ = lsC.Terminate(ctx) })
	host, _ := lsC.Host(ctx)
	port, _ := lsC.MappedPort(ctx, "4566/tcp")
	endpoint := fmt.Sprintf("http://%s:%s", host, port.Port())

	client := s3.New(s3.Options{
		Region:       "us-east-1",
		Credentials:  awscreds.NewStaticCredentialsProvider("test", "test", ""),
		BaseEndpoint: aws.String(endpoint),
		UsePathStyle: true,
	})
	if _, err := client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String(bucket)}); err != nil {
		t.Fatalf("create platform bucket: %v", err)
	}
	return client, endpoint
}
