//go:build integration

package s3gateway_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awscreds "github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/s3gateway"
	"github.com/excalibase/provisioning-poc/internal/s3keys"
	"github.com/excalibase/provisioning-poc/internal/storagesvc"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
	"github.com/go-chi/chi/v5"
	testcontainers "github.com/testcontainers/testcontainers-go"
	tclocalstack "github.com/testcontainers/testcontainers-go/modules/localstack"
)

type memSecrets struct {
	mu sync.Mutex
	m  map[string]string
}

func (s *memSecrets) Put(project, id, secret string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[project+"/"+id] = secret
	return nil
}

func (s *memSecrets) Get(project, id string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if secret, ok := s.m[project+"/"+id]; ok {
		return secret, nil
	}
	return "", s3keys.ErrSecretMissing
}

func (s *memSecrets) Delete(project, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, project+"/"+id)
	return nil
}

type everyoneStands struct{}

func (everyoneStands) CanUse(context.Context, string, string) (bool, error) { return true, nil }

type storageBuckets struct{ svc *storagesvc.Service }

func (b storageBuckets) BucketExists(ctx context.Context, project, name string) (bool, error) {
	_, err := b.svc.Bucket(ctx, project, name)
	if err == storagesvc.ErrBucketNotFound {
		return false, nil
	}
	return err == nil, err
}

func startLocalstack(ctx context.Context, t *testing.T, bucket string) string {
	t.Helper()
	if err := imagepull.EnsureLocal(ctx, testimages.Localstack37); err != nil {
		t.Fatal(err)
	}
	container, err := containerstart.Start(ctx, func() (*tclocalstack.LocalStackContainer, error) {
		return tclocalstack.Run(ctx, testimages.Localstack37, testcontainers.WithEnv(map[string]string{"SERVICES": "s3"}))
	}, containerstart.Terminate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = container.Terminate(ctx) })
	host, _ := container.Host(ctx)
	port, _ := container.MappedPort(ctx, "4566/tcp")
	endpoint := fmt.Sprintf("http://%s:%s", host, port.Port())
	admin := s3.New(s3.Options{Region: "us-east-1", BaseEndpoint: aws.String(endpoint), UsePathStyle: true,
		Credentials: awscreds.NewStaticCredentialsProvider("test", "test", "")})
	if _, err := admin.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String(bucket)}); err != nil {
		t.Fatal(err)
	}
	return endpoint
}

// serveUploadLinks gives the service the platform's own link routes, which
// every upload link names (EXC-1076).
func serveUploadLinks(t *testing.T, svc *storagesvc.Service) {
	t.Helper()
	router := chi.NewRouter()
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	signer, err := storagesvc.NewLinkSigner(server.URL, []byte("s3gateway-test-link-secret"))
	if err != nil {
		t.Fatal(err)
	}
	svc.SetLinkSigner(signer)
	handler.NewStorageHandler(svc, nil).LinkRoutes(router)
}

// upload stores an object the way every writer does: staged, confirmed, then
// recorded in the catalogue.
func upload(ctx context.Context, t *testing.T, svc *storagesvc.Service, project, bucket, key string, body []byte) {
	t.Helper()
	signed, err := svc.SignUploadURL(ctx, project, bucket, "", storagesvc.UploadURLRequest{Key: key, MimeType: "application/octet-stream", Size: int64(len(body))})
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodPut, signed.URL, bytes.NewReader(body))
	req.Header.Set("Content-Type", signed.Headers["Content-Type"])
	req.ContentLength = int64(len(body))
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("stage %s: %v %v", key, err, resp)
	}
	_ = resp.Body.Close()
	if _, err := svc.ConfirmUpload(ctx, project, bucket, "", "", storagesvc.ConfirmUploadRequest{Key: key, UploadID: signed.UploadID}); err != nil {
		t.Fatal(err)
	}
}

func TestRealClientsAgainstARealStore(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	platform := pgstore.New(t)
	endpoint := startLocalstack(ctx, t, "excalibase-it")
	r2, err := storagesvc.NewR2Client(storagesvc.R2Config{AccessKeyID: "test", SecretAccessKey: "test", Region: "us-east-1",
		Endpoint: endpoint, InternalEndpoint: endpoint, Bucket: "excalibase-it"})
	if err != nil {
		t.Fatal(err)
	}
	svc := storagesvc.NewService(platform, r2, nil)
	serveUploadLinks(t, svc)
	if err := platform.CreateUser(ctx, &domain.User{ID: "dev", Username: "dev", Email: "dev@example.test", PasswordHash: "x", Role: "user", Active: true}); err != nil {
		t.Fatal(err)
	}
	keys := s3keys.NewService(s3keys.NewPostgresStore(platform.DB()), &memSecrets{m: map[string]string{}}, everyoneStands{}, storageBuckets{svc})

	for _, c := range []struct{ project, bucket string }{{"proj-it", "photos"}, {"proj-it", "backups"}, {"proj-other", "theirs"}} {
		if _, err := svc.CreateBucket(ctx, c.project, storagesvc.CreateBucketRequest{Name: c.bucket}); err != nil {
			t.Fatal(err)
		}
	}
	big := make([]byte, 24<<20)
	_, _ = rand.Read(big)
	upload(ctx, t, svc, "proj-it", "photos", "big.bin", big)
	upload(ctx, t, svc, "proj-it", "photos", "docs/readme.txt", []byte("read me"))
	upload(ctx, t, svc, "proj-other", "theirs", "plans.txt", []byte("not yours"))

	router := chi.NewRouter()
	handler.NewS3GatewayHandler(keys, svc).Routes(router)
	control := httptest.NewServer(router)
	defer control.Close()
	httpControl, _ := s3gateway.NewHTTPControl(control.URL, func() (string, error) { return "t", nil })
	gateway := httptest.NewServer(s3gateway.New(s3gateway.Config{
		Control: httpControl, Failures: s3gateway.NewFailures(ratelimit.NewMemory(), 0, 0), Store: http.DefaultClient,
	}))
	defer gateway.Close()

	issue := func(perms s3keys.Permissions) (*s3.Client, *s3keys.Key) {
		secret, key, err := keys.Create(credgen.Unchecked(ctx), s3keys.CreateRequest{ProjectID: "proj-it", Name: "it", Actor: "dev", Permissions: perms})
		if err != nil {
			t.Fatal(err)
		}
		return s3.New(s3.Options{Region: "us-east-1", BaseEndpoint: aws.String(gateway.URL), UsePathStyle: true,
			Credentials: awscreds.NewStaticCredentialsProvider(key.AccessKeyID, secret, ""), RetryMaxAttempts: 1}), key
	}
	reader, readerKey := issue(s3keys.Permissions{Read: true})
	env := &itEnv{ctx: ctx, svc: svc, r2: r2, keys: keys, reader: reader, readerKey: readerKey, big: big, endpoint: endpoint, issue: issue}
	t.Run("a large object streams back intact, whole and by range", env.largeObject)
	t.Run("listing comes from the catalogue", env.listing)
	t.Run("bytes in the store with no catalogue row are not there", env.orphans)
	t.Run("another project's bucket is unreachable", env.otherProject)
	t.Run("flags are enforced", env.flags)
	t.Run("a put lands through staging and reads back byte for byte", env.putRoundTrip)
	t.Run("user metadata is kept, returned and replaced by the next put", env.putMetadata)
	t.Run("an empty file is stored, listed, read and deleted", env.putEmpty)
	t.Run("puts obey the bucket's cap, the key's flags and the project", env.putLimits)
	t.Run("deletes remove bytes and rows", env.deletes)
	t.Run("a multipart upload of three parts reads back byte for byte", env.multipart)
	t.Run("a multipart upload's metadata is stored, returned and replaced", env.multipartMetadata)
	t.Run("an aborted upload with metadata leaves nothing; over-limit metadata is refused at create", env.multipartMetadataAbortAndLimit)
	t.Run("an upload id opens for its own key; abort ends it; parts obey the cap", env.multipartAbortAndIds)
	t.Run("a revoked key stops at once", env.revoked)
}

type itEnv struct {
	ctx       context.Context //nolint:containedctx // a test environment, one per test
	svc       *storagesvc.Service
	r2        *storagesvc.R2Client
	keys      *s3keys.Service
	reader    *s3.Client
	readerKey *s3keys.Key
	big       []byte
	endpoint  string
	issue     func(s3keys.Permissions) (*s3.Client, *s3keys.Key)
}

func (e *itEnv) largeObject(t *testing.T) {
	object, err := e.reader.GetObject(e.ctx, &s3.GetObjectInput{Bucket: aws.String("photos"), Key: aws.String("big.bin")})
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.New()
	n, err := io.Copy(hash, object.Body)
	if err != nil || n != int64(len(e.big)) || fmt.Sprintf("%x", hash.Sum(nil)) != fmt.Sprintf("%x", sha256.Sum256(e.big)) {
		t.Fatalf("read %d bytes, %v", n, err)
	}
	part, err := e.reader.GetObject(e.ctx, &s3.GetObjectInput{Bucket: aws.String("photos"), Key: aws.String("big.bin"), Range: aws.String("bytes=1048576-1048585")})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(part.Body)
	if !bytes.Equal(got, e.big[1048576:1048586]) || aws.ToString(part.ContentRange) != "bytes 1048576-1048585/"+strconv.Itoa(len(e.big)) {
		t.Fatalf("range = %x %s", got, aws.ToString(part.ContentRange))
	}
}

func (e *itEnv) listing(t *testing.T) {
	out, err := e.reader.ListObjectsV2(e.ctx, &s3.ListObjectsV2Input{Bucket: aws.String("photos"), Delimiter: aws.String("/")})
	if err != nil || len(out.Contents) != 1 || aws.ToString(out.Contents[0].Key) != "big.bin" || len(out.CommonPrefixes) != 1 {
		t.Fatalf("%v %v", out, err)
	}
	buckets, err := e.reader.ListBuckets(e.ctx, &s3.ListBucketsInput{})
	if err != nil || len(buckets.Buckets) != 2 {
		t.Fatalf("%v %v", buckets, err)
	}
}

func (e *itEnv) orphans(t *testing.T) {
	bucket, _ := e.svc.Bucket(e.ctx, "proj-it", "photos")
	admin := s3.New(s3.Options{Region: "us-east-1", BaseEndpoint: aws.String(e.endpoint), UsePathStyle: true, Credentials: awscreds.NewStaticCredentialsProvider("test", "test", "")})
	_, err := admin.PutObject(e.ctx, &s3.PutObjectInput{Bucket: aws.String("excalibase-it"), Key: aws.String("projects/proj-it/buckets/" + bucket.ID + "/orphan.txt"), Body: bytes.NewReader([]byte("x"))})
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.reader.GetObject(e.ctx, &s3.GetObjectInput{Bucket: aws.String("photos"), Key: aws.String("orphan.txt")})
	if errorCode(t, err) != "NoSuchKey" {
		t.Fatalf("err = %v", err)
	}
}

func (e *itEnv) otherProject(t *testing.T) {
	_, err := e.reader.GetObject(e.ctx, &s3.GetObjectInput{Bucket: aws.String("theirs"), Key: aws.String("plans.txt")})
	if errorCode(t, err) != "NoSuchBucket" {
		t.Fatalf("err = %v", err)
	}
}

func (e *itEnv) flags(t *testing.T) {
	_, err := e.reader.PutObject(e.ctx, &s3.PutObjectInput{Bucket: aws.String("photos"), Key: aws.String("w.txt"), Body: bytes.NewReader([]byte("x"))})
	if errorCode(t, err) != "AccessDenied" {
		t.Errorf("read-only key writing: %v", err)
	}
	writer, _ := e.issue(s3keys.Permissions{Read: true, Write: true})
	_, err = writer.DeleteObject(e.ctx, &s3.DeleteObjectInput{Bucket: aws.String("photos"), Key: aws.String("big.bin")})
	if errorCode(t, err) != "AccessDenied" {
		t.Errorf("key without delete deleting: %v", err)
	}
	_, err = writer.DeleteObjects(e.ctx, &s3.DeleteObjectsInput{Bucket: aws.String("photos"), Delete: &types.Delete{Objects: []types.ObjectIdentifier{{Key: aws.String("big.bin")}}}})
	if errorCode(t, err) != "AccessDenied" {
		t.Errorf("key without delete deleting many: %v", err)
	}
}

func (e *itEnv) revoked(t *testing.T) {
	if _, err := e.keys.Revoke(e.ctx, "proj-it", e.readerKey.ID); err != nil {
		t.Fatal(err)
	}
	_, err := e.reader.ListBuckets(e.ctx, &s3.ListBucketsInput{})
	if errorCode(t, err) != "AccessDenied" {
		t.Fatalf("err = %v", err)
	}
}
