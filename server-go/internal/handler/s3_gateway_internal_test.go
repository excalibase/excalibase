package handler

import (
	"bytes"
	"context"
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
	signing   []byte // the key's grant key
	authErr   error
	accessErr error
	accessed  []string
}

func (f *fakeGatewayKeys) failAuth(err error)   { f.authErr = err }
func (f *fakeGatewayKeys) failAccess(err error) { f.accessErr = err }

func (f *fakeGatewayKeys) Authenticate(context.Context, sigv4.Check) (*s3keys.Key, []byte, error) {
	return f.key, f.signing, f.authErr
}

func (f *fakeGatewayKeys) Access(_ context.Context, accessKeyID, bucket string, op s3keys.Operation) (*s3keys.Key, []byte, error) {
	f.accessed = append(f.accessed, accessKeyID+"|"+bucket)
	if f.accessErr != nil {
		return nil, nil, f.accessErr
	}
	if f.key == nil || !f.key.Permits(bucket, op) {
		return nil, nil, s3keys.ErrNotPermitted
	}
	return f.key, f.signing, nil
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
	now      time.Time
}

// grant is what the control plane's authorize would have sealed for the call.
func (g *gatewayRig) grant(op, bucket, subject string) string {
	return g.grantFor("EXS3KEY", op, bucket, subject, g.now.Add(wire.GrantTTL))
}

func (g *gatewayRig) grantFor(keyID, op, bucket, subject string, expires time.Time) string {
	return wire.SealGrant(g.identity.signing, wire.GrantClaims{KeyID: keyID, Op: op, Bucket: bucket, Subject: subject, Expires: expires.Unix()})
}

func newGatewayRig() *gatewayRig {
	rig := &gatewayRig{
		identity: &fakeGatewayKeys{
			key:     &s3keys.Key{ProjectID: "proj-1", AccessKeyID: "EXS3KEY", Buckets: []string{"photos"}, Permissions: s3keys.Permissions{Read: true}},
			signing: bytes.Repeat([]byte{7}, 32),
		},
		storage: &fakeGatewayStorage{},
		now:     time.Unix(1_700_000_000, 0),
	}
	r := chi.NewRouter()
	gateway := NewS3GatewayHandler(rig.identity, rig.storage)
	gateway.now = func() time.Time { return rig.now }
	gateway.Routes(r)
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

func TestS3GatewayAuthorize_AnswersAGrantNeverAKeyOnlyForAnOperationTheKeyMayDo(t *testing.T) {
	rig := newGatewayRig()
	status, raw := rig.call(wire.Authorize, checkFor("GET", "/photos/a.txt"))
	var ok wire.AuthorizeResponse
	if status != http.StatusOK || json.Unmarshal(raw, &ok) != nil || ok.Grant == "" || bytes.Contains(raw, []byte("igningKey")) {
		t.Fatalf("%d %s", status, raw)
	}
	if err := wire.OpenGrant(rig.identity.signing, ok.Grant, wire.GrantClaims{KeyID: "EXS3KEY", Op: wire.OpGetObject, Bucket: "photos", Subject: "a.txt"}, rig.now); err != nil {
		t.Fatalf("the grant does not name the signed call: %v", err)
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
	status, raw := rig.call(wire.Buckets, wire.BucketRequest{AccessKeyID: "EXS3KEY", Grant: rig.grant(wire.OpListBuckets, "", "")})
	var listed wire.BucketsResponse
	if status != http.StatusOK || json.Unmarshal(raw, &listed) != nil || len(listed.Buckets) != 1 || listed.Buckets[0].Name != "photos" {
		t.Fatalf("%d %s", status, raw)
	}
	rig.storage.object = &storagesvc.Object{Key: "a.txt", Size: 4, ETag: `"x"`, MimeType: "text/plain"}
	rig.call(wire.Object, wire.ObjectRequest{AccessKeyID: "EXS3KEY", Grant: rig.grant(wire.OpGetObject, "photos", "a.txt"), Bucket: "photos", Key: "a.txt", WithURL: true})
	rig.storage.list = &storagesvc.S3ListResult{}
	rig.call(wire.Objects, wire.ListRequest{AccessKeyID: "EXS3KEY", Grant: rig.grant(wire.OpListObjects, "photos", ""), Bucket: "photos"})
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
			return rig.call(wire.Object, wire.ObjectRequest{AccessKeyID: "EXS3KEY", Grant: rig.grant(wire.OpHeadObject, "backups", "a.txt"), Bucket: "backups", Key: "a.txt"})
		},
		"list of another bucket": func() (int, []byte) {
			return rig.call(wire.Objects, wire.ListRequest{AccessKeyID: "EXS3KEY", Grant: rig.grant(wire.OpListObjects, "backups", ""), Bucket: "backups"})
		},
	} {
		status, raw := call()
		if body := errorOf(t, raw); status != http.StatusForbidden || body.Code != "AccessDenied" {
			t.Errorf("%s: %d %s", name, status, raw)
		}
	}
	rig.identity.failAccess(s3keys.ErrUnknownKey)
	status, raw := rig.call(wire.Bucket, wire.BucketRequest{AccessKeyID: "EXS3KEY", Grant: rig.grant(wire.OpHeadBucket, "photos", ""), Op: wire.OpHeadBucket, Bucket: "photos"})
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
		status, raw := rig.call(wire.Object, wire.ObjectRequest{AccessKeyID: "EXS3KEY", Grant: rig.grant(wire.OpHeadObject, "photos", "a.txt"), Bucket: "photos", Key: "a.txt"})
		if body := errorOf(t, raw); body.Code != want || status != body.Status || bytes.Contains(raw, []byte("10.0.0.5")) {
			t.Errorf("%v: %d %s, want %s", err, status, raw, want)
		}
	}
}

func (g *gatewayRig) allCalls(grant string) map[string]func() (int, []byte) {
	return map[string]func() (int, []byte){
		"buckets": func() (int, []byte) {
			return g.call(wire.Buckets, wire.BucketRequest{AccessKeyID: "EXS3KEY", Grant: grant, Op: wire.OpListBuckets})
		},
		"bucket": func() (int, []byte) {
			return g.call(wire.Bucket, wire.BucketRequest{AccessKeyID: "EXS3KEY", Grant: grant, Op: wire.OpHeadBucket, Bucket: "photos"})
		},
		"objects": func() (int, []byte) {
			return g.call(wire.Objects, wire.ListRequest{AccessKeyID: "EXS3KEY", Grant: grant, Bucket: "photos"})
		},
		"object": func() (int, []byte) {
			return g.call(wire.Object, wire.ObjectRequest{AccessKeyID: "EXS3KEY", Grant: grant, Bucket: "photos", Key: "a.txt", WithURL: true})
		},
	}
}

func TestS3GatewayCalls_AStolenServiceTokenAndAKeyIdWithoutAGrantReadNothing(t *testing.T) {
	rig := newGatewayRig()
	rig.storage.object = &storagesvc.Object{Key: "a.txt"}
	rig.storage.list = &storagesvc.S3ListResult{}
	for name, call := range rig.allCalls("") {
		status, raw := call()
		if body := errorOf(t, raw); status != http.StatusForbidden || body.Code != "AccessDenied" || bytes.Contains(raw, []byte("store.internal")) {
			t.Errorf("%s without a grant: %d %s", name, status, raw)
		}
	}
	if len(rig.storage.projects) != 0 {
		t.Fatalf("storage was reached without a grant: %v", rig.storage.projects)
	}
}

func TestS3GatewayCalls_AGrantCoversOnlyItsOwnKeyOperationBucketObjectAndTime(t *testing.T) {
	rig := newGatewayRig()
	rig.identity.key.Buckets = []string{"photos", "backups"}
	rig.storage.object = &storagesvc.Object{Key: "a.txt"}
	rig.storage.list = &storagesvc.S3ListResult{}
	object := func(grant string) int {
		status, _ := rig.call(wire.Object, wire.ObjectRequest{AccessKeyID: "EXS3KEY", Grant: grant, Bucket: "photos", Key: "a.txt", WithURL: true})
		return status
	}
	if status := object(rig.grant(wire.OpGetObject, "photos", "a.txt")); status != http.StatusOK {
		t.Fatalf("the matching grant: %d", status)
	}
	for name, grant := range map[string]string{
		"another bucket": rig.grant(wire.OpGetObject, "backups", "a.txt"),
		"another object": rig.grant(wire.OpGetObject, "photos", "b.txt"),
		"another op":     rig.grant(wire.OpHeadObject, "photos", "a.txt"),
		"a list grant":   rig.grant(wire.OpListObjects, "photos", "a.txt"),
		"another key":    rig.grantFor("EXS3OTHER", wire.OpGetObject, "photos", "a.txt", rig.now.Add(wire.GrantTTL)),
		"after expiry":   rig.grantFor("EXS3KEY", wire.OpGetObject, "photos", "a.txt", rig.now.Add(-time.Second)),
		"garbage":        "not-a-grant",
	} {
		if status := object(grant); status != http.StatusForbidden {
			t.Errorf("%s: %d, want 403", name, status)
		}
	}
	rig.now = rig.now.Add(wire.GrantTTL)
	if status := object(rig.grant(wire.OpGetObject, "photos", "a.txt")); status != http.StatusOK {
		t.Fatalf("a fresh grant later: %d", status)
	}
}

func TestS3GatewayCalls_ListGrantsBindThePrefixAndBucketGrantsTheirOperation(t *testing.T) {
	rig := newGatewayRig()
	rig.storage.list = &storagesvc.S3ListResult{}
	list := func(grant, prefix string) int {
		status, _ := rig.call(wire.Objects, wire.ListRequest{AccessKeyID: "EXS3KEY", Grant: grant, Bucket: "photos", Prefix: prefix})
		return status
	}
	if status := list(rig.grant(wire.OpListObjects, "photos", "a+b"), "a+b"); status != http.StatusOK {
		t.Fatalf("matching prefix: %d", status)
	}
	if status := list(rig.grant(wire.OpListObjects, "photos", "a+b"), "a b"); status != http.StatusForbidden {
		t.Fatalf("another prefix: %d", status)
	}
	headBucket := rig.grant(wire.OpHeadBucket, "photos", "")
	if status, _ := rig.call(wire.Bucket, wire.BucketRequest{AccessKeyID: "EXS3KEY", Grant: headBucket, Op: wire.OpBucketLocation, Bucket: "photos"}); status != http.StatusForbidden {
		t.Fatalf("a HeadBucket grant used as BucketLocation: %d", status)
	}
	if status, _ := rig.call(wire.Bucket, wire.BucketRequest{AccessKeyID: "EXS3KEY", Grant: rig.grant(wire.OpListObjects, "photos", ""), Op: wire.OpListObjects, Bucket: "photos"}); status != http.StatusForbidden {
		t.Fatalf("a grant for an operation that is not a bucket call: %d", status)
	}
}

// Without a grant, a key the bucket list leaves out answers exactly as one that covers the bucket.
func TestS3GatewayCalls_WithoutAGrantABucketTheKeyLeavesOutLooksTheSame(t *testing.T) {
	rig := newGatewayRig()
	rig.identity.key.Buckets = []string{"photos"}
	ask := func(bucket string) (int, string) {
		status, raw := rig.call(wire.Object, wire.ObjectRequest{AccessKeyID: "EXS3KEY", Grant: "", Bucket: bucket, Key: "a.txt"})
		return status, string(raw)
	}
	coveredStatus, covered := ask("photos")
	outsideStatus, outside := ask("backups")
	if coveredStatus != outsideStatus || covered != outside {
		t.Fatalf("covered %d %s, outside %d %s", coveredStatus, covered, outsideStatus, outside)
	}
}
