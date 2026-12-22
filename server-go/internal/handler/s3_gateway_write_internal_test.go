package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/s3gateway/wire"
	"github.com/excalibase/provisioning-poc/internal/s3keys"
	"github.com/excalibase/provisioning-poc/internal/storagesvc"
	"github.com/go-chi/chi/v5"
)

// cancelWatcher records, per write call, whether the context it was given was
// already cancelled: a client that hangs up must not abort a write half-way.
type cancelWatcher struct {
	fakeGatewayStorage
	cancelled map[string]bool
}

func (c *cancelWatcher) seen(name string, ctx context.Context) { c.cancelled[name] = ctx.Err() != nil }

func (c *cancelWatcher) S3BeginPut(context.Context, string, string, string, storagesvc.S3PutRequest) (*storagesvc.S3PutTicket, error) {
	return nil, nil
}
func (c *cancelWatcher) S3ConfirmPut(ctx context.Context, _, _, _, _ string, _ storagesvc.S3PutDone) (*storagesvc.S3Object, error) {
	c.seen("confirm", ctx)
	return &storagesvc.S3Object{}, nil
}
func (c *cancelWatcher) S3DiscardPut(ctx context.Context, _, _, _ string) error {
	c.seen("discard", ctx)
	return nil
}
func (c *cancelWatcher) S3Delete(ctx context.Context, _, _, _ string) error {
	c.seen("delete", ctx)
	return nil
}

func TestS3GatewayWrites_AClientThatHangsUpDoesNotAbortAConfirmDiscardOrDelete(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	signing := bytes.Repeat([]byte{7}, 32)
	keys := &fakeGatewayKeys{
		key:     &s3keys.Key{ProjectID: "proj-1", AccessKeyID: "EXS3KEY", Buckets: []string{"photos"}, Permissions: s3keys.Permissions{Read: true, Write: true, Delete: true}},
		signing: signing,
	}
	storage := &cancelWatcher{cancelled: map[string]bool{}}
	gateway := NewS3GatewayHandler(keys, storage)
	gateway.now = func() time.Time { return now }
	router := chi.NewRouter()
	gateway.Routes(router)
	seal := func(op, subject, ref string) string {
		return wire.SealGrant(signing, wire.GrantClaims{KeyID: "EXS3KEY", Op: op, Bucket: "photos", Subject: subject, Ref: ref, Expires: now.Add(wire.GrantTTL).Unix()})
	}
	calls := map[string]struct {
		path string
		body any
	}{
		"confirm": {wire.PutDone, wire.PutDoneRequest{AccessKeyID: "EXS3KEY", Ticket: seal(wire.OpPutDone, "a.txt", "upl_1"), Bucket: "photos", Key: "a.txt", UploadID: "upl_1"}},
		"discard": {wire.PutDone, wire.PutDoneRequest{AccessKeyID: "EXS3KEY", Ticket: seal(wire.OpPutDone, "a.txt", "upl_1"), Bucket: "photos", Key: "a.txt", UploadID: "upl_1", Discard: true}},
		"delete":  {wire.Delete, wire.DeleteRequest{AccessKeyID: "EXS3KEY", Grant: seal(wire.OpDeleteObject, "a.txt", ""), Bucket: "photos", Key: "a.txt"}},
	}
	for name, call := range calls {
		raw, _ := json.Marshal(call.body)
		ctx, cancel := context.WithCancel(context.Background())
		req := httptest.NewRequest(http.MethodPost, wire.Path+call.path, bytes.NewReader(raw)).WithContext(ctx)
		cancel()
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
		if cancelled, ran := storage.cancelled[name]; !ran || cancelled {
			t.Errorf("%s: ran=%v with a cancelled context=%v", name, ran, cancelled)
		}
	}
	many, _ := json.Marshal(wire.DeleteManyRequest{AccessKeyID: "EXS3KEY", Grant: seal(wire.OpDeleteObjects, "", ""), Bucket: "photos", Keys: []string{"a.txt"}})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	delete(storage.cancelled, "delete")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, wire.Path+wire.DeleteMany, bytes.NewReader(many)).WithContext(ctx))
	if cancelled, ran := storage.cancelled["delete"]; rec.Code != http.StatusOK || !ran || cancelled {
		t.Errorf("deletemany: %d ran=%v cancelled=%v", rec.Code, ran, cancelled)
	}
}

// The reaper keeps a joined multipart object as long as an upload may stay open; the gateway's grant says how
// long that is, so the two must be the same number.
func TestTheReapersMultipartKeepMatchesTheGrantsOpenTime(t *testing.T) {
	if storagesvc.MultipartTTL != wire.MultipartTTL {
		t.Fatalf("the reaper keeps a joined multipart object for %v, an upload may stay open for %v", storagesvc.MultipartTTL, wire.MultipartTTL)
	}
}
