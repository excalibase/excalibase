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

// scriptedWriter answers each write call from a field, and records what it was asked.
type scriptedWriter struct {
	fakeGatewayStorage
	ticket     *storagesvc.S3PutTicket
	beginErr   error
	confirmErr error
	discardErr error
	deleteErr  map[string]error
	begun      []storagesvc.S3PutRequest
	tiersSeen  []string
	deleted    []string
	discarded  []string
	confirmed  []map[string]string
}

func (s *scriptedWriter) S3BeginPut(_ context.Context, _, _, tier string, req storagesvc.S3PutRequest) (*storagesvc.S3PutTicket, error) {
	s.begun = append(s.begun, req)
	s.tiersSeen = append(s.tiersSeen, tier)
	return s.ticket, s.beginErr
}
func (s *scriptedWriter) S3ConfirmPut(_ context.Context, _, _, tier, owner string, done storagesvc.S3PutDone) (*storagesvc.S3Object, error) {
	s.confirmed = append(s.confirmed, done.Metadata)
	s.tiersSeen = append(s.tiersSeen, tier+"|"+owner)
	if s.confirmErr != nil {
		return nil, s.confirmErr
	}
	return &storagesvc.S3Object{ETag: "etag-1"}, nil
}
func (s *scriptedWriter) S3DiscardPut(_ context.Context, _, _, uploadID string) error {
	s.discarded = append(s.discarded, uploadID)
	return s.discardErr
}
func (s *scriptedWriter) S3Delete(_ context.Context, _, _, key string) error {
	s.deleted = append(s.deleted, key)
	return s.deleteErr[key]
}

type writeRig struct {
	writer  *scriptedWriter
	keys    *fakeGatewayKeys
	gateway *S3GatewayHandler
	router  http.Handler
	now     time.Time
}

func newWriteRig(t *testing.T) *writeRig {
	t.Helper()
	rig := &writeRig{
		writer: &scriptedWriter{ticket: &storagesvc.S3PutTicket{URL: "http://store/put", UploadID: "upl_1", Headers: map[string]string{"Content-Type": "text/plain"}}, deleteErr: map[string]error{}},
		keys: &fakeGatewayKeys{
			key:     &s3keys.Key{ID: "k-1", ProjectID: "proj-1", AccessKeyID: "EXS3KEY", Buckets: []string{"photos"}, Permissions: s3keys.Permissions{Read: true, Write: true, Delete: true}},
			signing: bytes.Repeat([]byte{7}, 32),
		},
		now: time.Unix(1_700_000_000, 0),
	}
	rig.gateway = NewS3GatewayHandler(rig.keys, rig.writer)
	rig.gateway.now = func() time.Time { return rig.now }
	r := chi.NewRouter()
	rig.gateway.Routes(r)
	rig.router = r
	return rig
}

func (w *writeRig) seal(op, subject, ref string) string {
	return wire.SealGrant(w.keys.signing, wire.GrantClaims{KeyID: "EXS3KEY", Op: op, Bucket: "photos", Subject: subject, Ref: ref, Expires: w.now.Add(wire.GrantTTL).Unix()})
}

func (w *writeRig) post(name string, body any) (int, []byte) {
	raw, _ := json.Marshal(body)
	rec := httptest.NewRecorder()
	w.router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, wire.Path+name, bytes.NewReader(raw)))
	return rec.Code, rec.Body.Bytes()
}

func (w *writeRig) put(contentType string) wire.PutRequest {
	return wire.PutRequest{AccessKeyID: "EXS3KEY", Grant: w.seal(wire.OpPutObject, "a.txt", ""), Bucket: "photos", Key: "a.txt", Size: 5, ContentType: contentType}
}

func TestS3GatewayPut_SealsATicketForTheUploadAndDefaultsTheContentType(t *testing.T) {
	rig := newWriteRig(t)
	status, raw := rig.post(wire.Put, rig.put("  "))
	var reply wire.PutResponse
	if status != http.StatusOK || json.Unmarshal(raw, &reply) != nil || reply.UploadID != "upl_1" || reply.URL != "http://store/put" {
		t.Fatalf("%d %s", status, raw)
	}
	if rig.writer.begun[0].MimeType != defaultPutContent || rig.writer.tiersSeen[0] != defaultTier {
		t.Errorf("begun %+v tier %v", rig.writer.begun, rig.writer.tiersSeen)
	}
	opened := wire.GrantClaims{KeyID: "EXS3KEY", Op: wire.OpPutDone, Bucket: "photos", Subject: "a.txt", Ref: "upl_1"}
	if err := wire.OpenGrant(rig.keys.signing, reply.Ticket, opened, rig.now); err != nil {
		t.Fatalf("the ticket does not name this upload: %v", err)
	}
	other := opened
	other.Subject = "b.txt"
	if wire.OpenGrant(rig.keys.signing, reply.Ticket, other, rig.now) == nil {
		t.Error("the ticket for one key opened for another")
	}
}

func TestS3GatewayPut_Refusals(t *testing.T) {
	cases := map[string]struct {
		mutate func(*writeRig, *wire.PutRequest)
		status int
		code   string
	}{
		"a grant for another key": {func(w *writeRig, r *wire.PutRequest) { r.Grant = w.seal(wire.OpPutObject, "other.txt", "") }, 403, "AccessDenied"},
		"a read-only key":         {func(w *writeRig, _ *wire.PutRequest) { w.keys.key.Permissions = s3keys.Permissions{Read: true} }, 403, "AccessDenied"},
		"a tier lookup that fails": {func(w *writeRig, _ *wire.PutRequest) {
			w.gateway.WithTiers(func(string) (string, error) { return "", errors.New("db down") })
		}, 503, "ServiceUnavailable"},
		"an object over the limit": {func(w *writeRig, _ *wire.PutRequest) { w.writer.beginErr = storagesvc.ErrEntityTooLarge }, 400, "EntityTooLarge"},
		"a missing bucket":         {func(w *writeRig, _ *wire.PutRequest) { w.writer.beginErr = storagesvc.ErrBucketNotFound }, 404, "NoSuchBucket"},
		"a rejected key":           {func(w *writeRig, _ *wire.PutRequest) { w.writer.beginErr = &storagesvc.ValidationError{Msg: "bad key"} }, 400, "InvalidArgument"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			rig := newWriteRig(t)
			request := rig.put("text/plain")
			c.mutate(rig, &request)
			status, raw := rig.post(wire.Put, request)
			if body := errorOf(t, raw); status != c.status || body.Code != c.code {
				t.Fatalf("%d %s", status, raw)
			}
		})
	}
	rig := newWriteRig(t)
	if status, raw := rig.post(wire.Put, "not an object"); status != http.StatusBadRequest || errorOf(t, raw).Code != "InvalidRequest" {
		t.Errorf("malformed body: %d %s", status, raw)
	}
}

func TestS3GatewayPut_UsesThePlanTheTierLookupNames(t *testing.T) {
	rig := newWriteRig(t)
	rig.gateway.WithTiers(func(projectID string) (string, error) { return "PRO-" + projectID, nil })
	if status, raw := rig.post(wire.Put, rig.put("text/plain")); status != http.StatusOK {
		t.Fatalf("%d %s", status, raw)
	}
	if rig.writer.tiersSeen[0] != "PRO-proj-1" {
		t.Errorf("tier %v", rig.writer.tiersSeen)
	}
}

func TestS3GatewayWrites_AreNotImplementedWithoutAWriter(t *testing.T) {
	keys := &fakeGatewayKeys{key: &s3keys.Key{ProjectID: "p"}, signing: bytes.Repeat([]byte{7}, 32)}
	router := chi.NewRouter()
	NewS3GatewayHandler(keys, &fakeGatewayStorage{}).Routes(router)
	for _, name := range []string{wire.Put, wire.PutDone, wire.Delete, wire.DeleteMany} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, wire.Path+name, bytes.NewReader([]byte("{}"))))
		if rec.Code != http.StatusNotImplemented || errorOf(t, rec.Body.Bytes()).Code != "NotImplemented" {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
	}
}

func (w *writeRig) done(discard bool) wire.PutDoneRequest {
	return wire.PutDoneRequest{AccessKeyID: "EXS3KEY", Ticket: w.seal(wire.OpPutDone, "a.txt", "upl_1"), Bucket: "photos", Key: "a.txt", UploadID: "upl_1", Discard: discard}
}

func TestS3GatewayPutDone_ConfirmsUnderTheKeyAsOwnerAndDiscardsOnRequest(t *testing.T) {
	rig := newWriteRig(t)
	status, raw := rig.post(wire.PutDone, rig.done(false))
	var reply wire.PutDoneResponse
	if status != http.StatusOK || json.Unmarshal(raw, &reply) != nil || reply.ETag != "etag-1" {
		t.Fatalf("%d %s", status, raw)
	}
	if rig.writer.tiersSeen[0] != defaultTier+"|"+s3OwnerPrefix+"k-1" {
		t.Errorf("owner or tier: %v", rig.writer.tiersSeen)
	}
	if status, raw := rig.post(wire.PutDone, rig.done(true)); status != http.StatusOK || len(rig.writer.discarded) != 1 || rig.writer.discarded[0] != "upl_1" {
		t.Errorf("discard: %d %s %v", status, raw, rig.writer.discarded)
	}
}

func TestS3GatewayPutDone_Refusals(t *testing.T) {
	cases := map[string]struct {
		mutate  func(*writeRig, *wire.PutDoneRequest)
		discard bool
		status  int
		code    string
	}{
		"a ticket for another upload": {func(w *writeRig, r *wire.PutDoneRequest) { r.UploadID = "upl_2" }, false, 403, "AccessDenied"},
		"a ticket that expired":       {func(w *writeRig, _ *wire.PutDoneRequest) { w.now = w.now.Add(2 * wire.GrantTTL) }, false, 403, "AccessDenied"},
		"a confirm refused for size":  {func(w *writeRig, _ *wire.PutDoneRequest) { w.writer.confirmErr = storagesvc.ErrEntityTooLarge }, false, 400, "EntityTooLarge"},
		"a discard that fails":        {func(w *writeRig, _ *wire.PutDoneRequest) { w.writer.discardErr = errors.New("store down") }, true, 503, "ServiceUnavailable"},
		"a tier lookup that fails": {func(w *writeRig, _ *wire.PutDoneRequest) {
			w.gateway.WithTiers(func(string) (string, error) { return "", errors.New("db down") })
		}, false, 503, "ServiceUnavailable"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			rig := newWriteRig(t)
			request := rig.done(c.discard)
			c.mutate(rig, &request)
			status, raw := rig.post(wire.PutDone, request)
			if body := errorOf(t, raw); status != c.status || body.Code != c.code {
				t.Fatalf("%d %s", status, raw)
			}
		})
	}
	rig := newWriteRig(t)
	if status, _ := rig.post(wire.PutDone, "nope"); status != http.StatusBadRequest {
		t.Errorf("malformed body: %d", status)
	}
}

func TestS3GatewayDelete_RemovesOnlyWhatTheGrantNamesAndMapsFailures(t *testing.T) {
	rig := newWriteRig(t)
	request := wire.DeleteRequest{AccessKeyID: "EXS3KEY", Grant: rig.seal(wire.OpDeleteObject, "a.txt", ""), Bucket: "photos", Key: "a.txt"}
	if status, raw := rig.post(wire.Delete, request); status != http.StatusOK || len(rig.writer.deleted) != 1 {
		t.Fatalf("%d %s", status, raw)
	}
	request.Key = "b.txt"
	if status, _ := rig.post(wire.Delete, request); status != http.StatusForbidden || len(rig.writer.deleted) != 1 {
		t.Errorf("a grant for a.txt deleted b.txt: %d %v", status, rig.writer.deleted)
	}
	request.Key = "a.txt"
	rig.writer.deleteErr["a.txt"] = storagesvc.ErrBucketNotFound
	if status, raw := rig.post(wire.Delete, request); status != http.StatusNotFound || errorOf(t, raw).Code != "NoSuchBucket" {
		t.Errorf("%d %s", status, raw)
	}
	if status, _ := rig.post(wire.Delete, "nope"); status != http.StatusBadRequest {
		t.Errorf("malformed body: %d", status)
	}
}

func TestS3GatewayDeleteMany_AnswersEachKeyItsOwnOutcome(t *testing.T) {
	rig := newWriteRig(t)
	rig.writer.deleteErr["gone-bucket"] = storagesvc.ErrBucketNotFound
	rig.writer.deleteErr["invalid"] = &storagesvc.ValidationError{Msg: "no such shape"}
	rig.writer.deleteErr["refused"] = &sigv4.Error{Status: 403, Code: "AccessDenied", Message: "no"}
	rig.writer.deleteErr["broken"] = errors.New("store down")
	keys := []string{"ok", "gone-bucket", "invalid", "refused", "broken", "../escape"}
	request := wire.DeleteManyRequest{AccessKeyID: "EXS3KEY", Grant: rig.seal(wire.OpDeleteObjects, "", ""), Bucket: "photos", Keys: keys}
	status, raw := rig.post(wire.DeleteMany, request)
	var reply wire.DeleteManyResponse
	if status != http.StatusOK || json.Unmarshal(raw, &reply) != nil || len(reply.Results) != len(keys) {
		t.Fatalf("%d %s", status, raw)
	}
	want := []string{"", "NoSuchBucket", "InvalidArgument", "AccessDenied", "InternalError"}
	for i, code := range want {
		if reply.Results[i].Code != code {
			t.Errorf("%s: code %q, want %q", keys[i], reply.Results[i].Code, code)
		}
	}
	for _, name := range rig.writer.deleted {
		if name == "../escape" {
			t.Error("a key that fails the key check reached the store")
		}
	}
	if reply.Results[5].Code == "" {
		t.Error("an unsafe key was reported as deleted")
	}
}

func TestS3GatewayDeleteMany_RefusesAnEmptyOrOversizedListAndABadGrant(t *testing.T) {
	rig := newWriteRig(t)
	oversized := make([]string, wire.MaxDeleteKeys+1)
	for _, names := range [][]string{nil, oversized} {
		request := wire.DeleteManyRequest{AccessKeyID: "EXS3KEY", Grant: rig.seal(wire.OpDeleteObjects, "", ""), Bucket: "photos", Keys: names}
		if status, raw := rig.post(wire.DeleteMany, request); status != http.StatusBadRequest || errorOf(t, raw).Code != "MalformedXML" {
			t.Errorf("%d keys: %d %s", len(names), status, raw)
		}
	}
	bad := wire.DeleteManyRequest{AccessKeyID: "EXS3KEY", Grant: rig.seal(wire.OpDeleteObject, "", ""), Bucket: "photos", Keys: []string{"a"}}
	if status, _ := rig.post(wire.DeleteMany, bad); status != http.StatusForbidden || len(rig.writer.deleted) != 0 {
		t.Errorf("a single-delete grant authorised a batch: %d", status)
	}
	if status, _ := rig.post(wire.DeleteMany, "nope"); status != http.StatusBadRequest {
		t.Errorf("malformed body: %d", status)
	}
}

func TestTierFor_AProjectWithNoStoreOrNoInstanceHasTheTightestPlan(t *testing.T) {
	tier, err := (&StorageHandler{}).TierFor("proj-1")
	if err != nil || tier != defaultTier {
		t.Fatalf("tier %q err %v", tier, err)
	}
}

// The metadata a put carried is recorded with the object when its upload is accepted, and a put that carries
// more than S3 allows is refused before bytes are staged or accepted (EXC-1106).
func TestS3GatewayPut_UserMetadataIsRecordedWithTheObjectAndOversizeIsRefused(t *testing.T) {
	rig := newWriteRig(t)
	request := rig.done(false)
	request.Metadata = map[string]string{"color": "blue"}
	if status, raw := rig.post(wire.PutDone, request); status != http.StatusOK || len(rig.writer.confirmed) != 1 || rig.writer.confirmed[0]["color"] != "blue" {
		t.Fatalf("%d %s confirmed %v", status, raw, rig.writer.confirmed)
	}
	tooBig := map[string]string{"k": string(bytes.Repeat([]byte{'v'}, wire.MaxUserMetadataBytes))}
	begin := rig.put("text/plain")
	begin.Metadata = tooBig
	if status, raw := rig.post(wire.Put, begin); status != http.StatusBadRequest || errorOf(t, raw).Code != "MetadataTooLarge" || len(rig.writer.begun) != 0 {
		t.Fatalf("begin: %d %s begun %v", status, raw, rig.writer.begun)
	}
	done := rig.done(false)
	done.Metadata = tooBig
	if status, raw := rig.post(wire.PutDone, done); status != http.StatusBadRequest || errorOf(t, raw).Code != "MetadataTooLarge" || len(rig.writer.confirmed) != 1 {
		t.Fatalf("done: %d %s confirmed %v", status, raw, rig.writer.confirmed)
	}
}
