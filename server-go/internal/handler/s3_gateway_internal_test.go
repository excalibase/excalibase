package handler

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/s3gateway/sigv4"
	"github.com/excalibase/provisioning-poc/internal/s3gateway/wire"
	"github.com/excalibase/provisioning-poc/internal/s3keys"
	"github.com/excalibase/provisioning-poc/internal/storagesvc"
	"github.com/go-chi/chi/v5"
)

type fakeGatewayKeys struct {
	key       *s3keys.Key
	signing   []byte
	authErr   error
	accessErr error
	accessed  []string
}

func (f *fakeGatewayKeys) failAuth(err error)   { f.authErr = err }
func (f *fakeGatewayKeys) failAccess(err error) { f.accessErr = err }

func (f *fakeGatewayKeys) Authenticate(context.Context, sigv4.Check) (*s3keys.Key, []byte, error) {
	return f.key, f.signing, f.authErr
}

func (f *fakeGatewayKeys) Access(_ context.Context, accessKeyID, bucket string, op s3keys.Operation) (*s3keys.Key, error) {
	f.accessed = append(f.accessed, accessKeyID+"|"+bucket)
	if f.accessErr != nil {
		return nil, f.accessErr
	}
	if f.key == nil || !f.key.Permits(bucket, op) {
		return nil, s3keys.ErrNotPermitted
	}
	return f.key, nil
}

type fakeGatewayStorage struct {
	projects []string
	buckets  []storagesvc.Bucket
	err      error
	list     *storagesvc.S3ListResult
	object   *storagesvc.Object
}

func (f *fakeGatewayStorage) ListBuckets(_ context.Context, projectID string) ([]storagesvc.Bucket, error) {
	f.projects = append(f.projects, projectID)
	return f.buckets, f.err
}
func (f *fakeGatewayStorage) S3List(_ context.Context, projectID, _ string, _ storagesvc.S3ListRequest) (*storagesvc.S3ListResult, error) {
	f.projects = append(f.projects, projectID)
	return f.list, f.err
}
func (f *fakeGatewayStorage) S3Stat(_ context.Context, projectID, _, _ string) (*storagesvc.Object, error) {
	f.projects = append(f.projects, projectID)
	return f.object, f.err
}
func (f *fakeGatewayStorage) S3ReadURL(_ context.Context, projectID, _, _ string) (string, *storagesvc.Object, error) {
	f.projects = append(f.projects, projectID)
	return "http://store.internal/x", f.object, f.err
}

type gatewayRig struct {
	identity *fakeGatewayKeys
	storage  *fakeGatewayStorage
	router   http.Handler
}

func newGatewayRig() *gatewayRig {
	rig := &gatewayRig{
		identity: &fakeGatewayKeys{
			key:     &s3keys.Key{ProjectID: "proj-1", AccessKeyID: "EXS3KEY", Buckets: []string{"photos"}, Permissions: s3keys.Permissions{Read: true}},
			signing: bytes.Repeat([]byte{7}, 32),
		},
		storage: &fakeGatewayStorage{},
	}
	r := chi.NewRouter()
	NewS3GatewayHandler(rig.identity, rig.storage).Routes(r)
	rig.router = r
	return rig
}

func (g *gatewayRig) call(name string, body any) (int, []byte) {
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, wire.Path+name, bytes.NewReader(raw))
	rec := httptest.NewRecorder()
	g.router.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

func errorOf(t *testing.T, raw []byte) wire.ErrorBody {
	t.Helper()
	var body wire.ErrorBody
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	return body
}

func checkFor(method, path string) sigv4.Check {
	return sigv4.Check{AccessKeyID: "EXS3KEY", CanonicalRequest: method + "\n" + path + "\n\nhost:s3.test\n\nhost\nUNSIGNED-PAYLOAD"}
}

func TestS3GatewayAuthorize_AnswersTheSigningKeyOnlyForAnOperationTheKeyMayDo(t *testing.T) {
	rig := newGatewayRig()
	status, raw := rig.call(wire.Authorize, checkFor("GET", "/photos/a.txt"))
	var ok wire.AuthorizeResponse
	if status != http.StatusOK || json.Unmarshal(raw, &ok) != nil || ok.SigningKey != hex.EncodeToString(rig.identity.signing) {
		t.Fatalf("%d %s", status, raw)
	}
	for name, check := range map[string]sigv4.Check{
		"a write by a read-only key":     checkFor("PUT", "/photos/a.txt"),
		"a delete by a read-only key":    checkFor("DELETE", "/photos/a.txt"),
		"a bucket the key does not name": checkFor("GET", "/backups/a.txt"),
	} {
		status, raw := rig.call(wire.Authorize, check)
		if body := errorOf(t, raw); status != http.StatusForbidden || body.Code != "AccessDenied" {
			t.Errorf("%s: %d %s", name, status, raw)
		}
	}
}

func TestS3GatewayAuthorize_ReadsTheOperationFromWhatWasSignedAndRefusesBadPaths(t *testing.T) {
	rig := newGatewayRig()
	status, raw := rig.call(wire.Authorize, checkFor("GET", "/PHOTOS/a.txt"))
	if body := errorOf(t, raw); status != http.StatusBadRequest || body.Code != "InvalidBucketName" {
		t.Fatalf("%d %s", status, raw)
	}
	status, raw = rig.call(wire.Authorize, sigv4.Check{AccessKeyID: "EXS3KEY", CanonicalRequest: "garbage"})
	if body := errorOf(t, raw); status != http.StatusBadRequest || body.Code != "InvalidRequest" {
		t.Fatalf("%d %s", status, raw)
	}
}

func TestS3GatewayAuthorize_DeniedKeysAndOutagesAreDifferentAnswers(t *testing.T) {
	rig := newGatewayRig()
	rig.identity.failAuth(sigv4.ErrDenied)
	status, raw := rig.call(wire.Authorize, checkFor("GET", "/photos/a.txt"))
	if body := errorOf(t, raw); status != http.StatusForbidden || body.Code != "AccessDenied" {
		t.Fatalf("denied: %d %s", status, raw)
	}
	rig.identity.authErr = errors.New("platform database is down: password=hunter2")
	status, raw = rig.call(wire.Authorize, checkFor("GET", "/photos/a.txt"))
	if body := errorOf(t, raw); status != http.StatusServiceUnavailable || body.Code != "ServiceUnavailable" || bytes.Contains(raw, []byte("hunter2")) {
		t.Fatalf("outage: %d %s", status, raw)
	}
}

func TestS3GatewayCalls_ProjectAlwaysComesFromTheKeyAndAScopedKeySeesOnlyItsBuckets(t *testing.T) {
	rig := newGatewayRig()
	rig.identity.key.Read = true
	rig.storage.buckets = []storagesvc.Bucket{{Name: "photos", CreatedAt: time.Unix(1, 0)}, {Name: "backups"}}
	status, raw := rig.call(wire.Buckets, wire.BucketRequest{AccessKeyID: "EXS3KEY"})
	var listed wire.BucketsResponse
	if status != http.StatusOK || json.Unmarshal(raw, &listed) != nil || len(listed.Buckets) != 1 || listed.Buckets[0].Name != "photos" {
		t.Fatalf("%d %s", status, raw)
	}
	rig.storage.object = &storagesvc.Object{Key: "a.txt", Size: 4, ETag: `"x"`, MimeType: "text/plain"}
	rig.call(wire.Object, wire.ObjectRequest{AccessKeyID: "EXS3KEY", Bucket: "photos", Key: "a.txt", WithURL: true})
	rig.storage.list = &storagesvc.S3ListResult{}
	rig.call(wire.Objects, wire.ListRequest{AccessKeyID: "EXS3KEY", Bucket: "photos"})
	for _, project := range rig.storage.projects {
		if project != "proj-1" {
			t.Fatalf("storage was asked for project %q, never the key's own", project)
		}
	}
	if len(rig.storage.projects) != 3 {
		t.Fatalf("projects asked = %v", rig.storage.projects)
	}
}

func TestS3GatewayCalls_AKeyWithoutTheFlagOrBucketIsRefusedBeforeStorageIsTouched(t *testing.T) {
	rig := newGatewayRig()
	for name, call := range map[string]func() (int, []byte){
		"another bucket": func() (int, []byte) {
			return rig.call(wire.Object, wire.ObjectRequest{AccessKeyID: "EXS3KEY", Bucket: "backups", Key: "a.txt"})
		},
		"list of another bucket": func() (int, []byte) {
			return rig.call(wire.Objects, wire.ListRequest{AccessKeyID: "EXS3KEY", Bucket: "backups"})
		},
	} {
		status, raw := call()
		if body := errorOf(t, raw); status != http.StatusForbidden || body.Code != "AccessDenied" {
			t.Errorf("%s: %d %s", name, status, raw)
		}
	}
	rig.identity.failAccess(s3keys.ErrUnknownKey)
	status, raw := rig.call(wire.Bucket, wire.BucketRequest{AccessKeyID: "EXS3KEY", Bucket: "photos"})
	if body := errorOf(t, raw); status != http.StatusForbidden || body.Code != "AccessDenied" {
		t.Errorf("a revoked key: %d %s", status, raw)
	}
	if len(rig.storage.projects) != 0 {
		t.Fatalf("storage was reached: %v", rig.storage.projects)
	}
}

func TestS3GatewayCalls_StorageFailuresBecomeS3Errors(t *testing.T) {
	rig := newGatewayRig()
	for err, want := range map[error]string{
		storagesvc.ErrBucketNotFound:                  "NoSuchBucket",
		storagesvc.ErrObjectNotFound:                  "NoSuchKey",
		&storagesvc.ValidationError{Msg: "bad"}:       "InvalidArgument",
		errors.New("connect to 10.0.0.5:5432 failed"): "ServiceUnavailable",
	} {
		rig.storage.err = err
		status, raw := rig.call(wire.Object, wire.ObjectRequest{AccessKeyID: "EXS3KEY", Bucket: "photos", Key: "a.txt"})
		if body := errorOf(t, raw); body.Code != want || status != body.Status || bytes.Contains(raw, []byte("10.0.0.5")) {
			t.Errorf("%v: %d %s, want %s", err, status, raw, want)
		}
	}
}
