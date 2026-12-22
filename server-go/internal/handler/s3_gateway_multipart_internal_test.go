package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/s3gateway/wire"
	"github.com/excalibase/provisioning-poc/internal/s3keys"
	"github.com/excalibase/provisioning-poc/internal/storagesvc"
	"github.com/go-chi/chi/v5"
)

const (
	mpBucket = "photos"
	mpKey    = "big.bin"
)

type scriptedMultipart struct {
	fakeGatewayStorage
	ref         storagesvc.MultipartRef
	err         error
	page        *storagesvc.S3PartsPage
	created     []string
	tiers       []string
	linked      []int32
	linkSizes   []int64
	linkRefs    []storagesvc.MultipartRef
	completions []storagesvc.S3Completion
	owners      []string
	aborted     []storagesvc.MultipartRef
	listed      [][2]int32
}

func (s *scriptedMultipart) S3CreateMultipart(_ context.Context, projectID, _, tier, key, mimeType string) (*storagesvc.MultipartRef, error) {
	s.created = append(s.created, projectID+"|"+key+"|"+mimeType)
	s.tiers = append(s.tiers, tier)
	return &s.ref, s.err
}
func (s *scriptedMultipart) S3PartLink(_ context.Context, _, _, _ string, ref storagesvc.MultipartRef, number int32, size int64) (string, error) {
	s.linked = append(s.linked, number)
	s.linkSizes = append(s.linkSizes, size)
	s.linkRefs = append(s.linkRefs, ref)
	return "http://store.internal/part", s.err
}
func (s *scriptedMultipart) S3CompleteMultipart(_ context.Context, _, _, tier, owner string, done storagesvc.S3Completion) (*storagesvc.S3Object, error) {
	s.completions = append(s.completions, done)
	s.owners = append(s.owners, owner)
	s.tiers = append(s.tiers, tier)
	if s.err != nil {
		return nil, s.err
	}
	return &storagesvc.S3Object{ETag: "joined-1"}, nil
}
func (s *scriptedMultipart) S3AbortMultipart(_ context.Context, _, _ string, ref storagesvc.MultipartRef) error {
	s.aborted = append(s.aborted, ref)
	return s.err
}
func (s *scriptedMultipart) S3ListParts(_ context.Context, _, _ string, _ storagesvc.MultipartRef, after, limit int32) (*storagesvc.S3PartsPage, error) {
	s.listed = append(s.listed, [2]int32{after, limit})
	return s.page, s.err
}

type multipartRig struct {
	store  *scriptedMultipart
	keys   *fakeGatewayKeys
	router http.Handler
	now    time.Time
}

func newMultipartRig(t *testing.T) *multipartRig {
	t.Helper()
	rig := &multipartRig{
		store: &scriptedMultipart{ref: storagesvc.MultipartRef{StagingID: "stg_1", BackendID: "be_1"}},
		keys: &fakeGatewayKeys{
			key:     &s3keys.Key{ID: "k1", ProjectID: "proj-1", AccessKeyID: "EXS3KEY", Buckets: []string{mpBucket}, Permissions: s3keys.Permissions{Read: true, Write: true}},
			signing: bytes.Repeat([]byte{7}, 32),
		},
		now: time.Unix(1_700_000_000, 0),
	}
	gateway := NewS3GatewayHandler(rig.keys, rig.store)
	gateway.now = func() time.Time { return rig.now }
	router := chi.NewRouter()
	gateway.Routes(router)
	rig.router = router
	return rig
}

func (m *multipartRig) grant(op, key string) string {
	return wire.SealGrant(m.keys.signing, wire.GrantClaims{KeyID: "EXS3KEY", Op: op, Bucket: mpBucket, Subject: key, Expires: m.now.Add(wire.GrantTTL).Unix()})
}

func (m *multipartRig) uploadID(key, ref string, ttl time.Duration) string {
	return wire.SealGrant(m.keys.signing, wire.GrantClaims{KeyID: "EXS3KEY", Op: wire.OpMultipart, Bucket: mpBucket, Subject: key, Ref: ref, Expires: m.now.Add(ttl).Unix()})
}

func (m *multipartRig) upload(op string) wire.MultipartUpload {
	return wire.MultipartUpload{AccessKeyID: "EXS3KEY", Grant: m.grant(op, mpKey), Bucket: mpBucket, Key: mpKey, UploadID: m.uploadID(mpKey, "stg_1|be_1", wire.MultipartTTL)}
}

func (m *multipartRig) call(path string, body any) (int, []byte) {
	raw, _ := json.Marshal(body)
	rec := httptest.NewRecorder()
	m.router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, wire.Path+path, bytes.NewReader(raw)))
	return rec.Code, rec.Body.Bytes()
}

func (m *multipartRig) untouched(t *testing.T, why string) {
	t.Helper()
	s := m.store
	if len(s.created)+len(s.linked)+len(s.completions)+len(s.aborted)+len(s.listed) != 0 {
		t.Errorf("%s: storage was reached: %+v", why, s)
	}
}

func TestMultipartCreate_StartsAnUploadAndSealsAnIdThatOnlyThisKeyOpens(t *testing.T) {
	rig := newMultipartRig(t)
	status, raw := rig.call(wire.MultipartCreate, wire.MultipartCreateRequest{AccessKeyID: "EXS3KEY", Grant: rig.grant(wire.OpCreateMultipart, mpKey), Bucket: mpBucket, Key: mpKey, ContentType: "  image/png "})
	var reply wire.MultipartCreateResponse
	if status != http.StatusOK || json.Unmarshal(raw, &reply) != nil || reply.UploadID == "" {
		t.Fatalf("%d %s", status, raw)
	}
	if got := rig.store.created; len(got) != 1 || got[0] != "proj-1|big.bin|image/png" || rig.store.tiers[0] != defaultTier {
		t.Fatalf("storage was asked %v tier %v", got, rig.store.tiers)
	}
	ref, err := wire.OpenGrantRef(rig.keys.signing, reply.UploadID, wire.GrantClaims{KeyID: "EXS3KEY", Op: wire.OpMultipart, Bucket: mpBucket, Subject: mpKey}, rig.now)
	if err != nil || ref != "stg_1|be_1" {
		t.Fatalf("the id carries %q, %v", ref, err)
	}
	if _, err := wire.OpenGrantRef(rig.keys.signing, reply.UploadID, wire.GrantClaims{KeyID: "EXS3KEY", Op: wire.OpMultipart, Bucket: mpBucket, Subject: "other.bin"}, rig.now); err == nil {
		t.Fatal("the id opened for another key")
	}
	if _, err := wire.OpenGrantRef(rig.keys.signing, reply.UploadID, wire.GrantClaims{KeyID: "EXS3KEY", Op: wire.OpMultipart, Bucket: mpBucket, Subject: mpKey}, rig.now.Add(wire.MultipartTTL+time.Second)); err == nil {
		t.Fatal("the id outlived the upload time")
	}
}

// The metadata a client gives at CreateMultipartUpload rides inside the sealed upload id, so it reaches
// CompleteMultipartUpload, which stores it with the object (EXC-1154).
func TestMultipartCreate_SealsTheMetadataIntoTheUploadIdAndCompleteHandsItToStorage(t *testing.T) {
	rig := newMultipartRig(t)
	metadata := map[string]string{"color": "blue", "owner": "ops|team"}
	status, raw := rig.call(wire.MultipartCreate, wire.MultipartCreateRequest{AccessKeyID: "EXS3KEY", Grant: rig.grant(wire.OpCreateMultipart, mpKey), Bucket: mpBucket, Key: mpKey, Metadata: metadata})
	var reply wire.MultipartCreateResponse
	if status != http.StatusOK || json.Unmarshal(raw, &reply) != nil || reply.UploadID == "" {
		t.Fatalf("%d %s", status, raw)
	}
	upload := rig.upload(wire.OpCompleteMultipart)
	upload.UploadID = reply.UploadID
	status, raw = rig.call(wire.MultipartComplete, wire.MultipartCompleteRequest{MultipartUpload: upload, Parts: []wire.PartRef{{Number: 1, ETag: "a"}}})
	if status != http.StatusOK || len(rig.store.completions) != 1 {
		t.Fatalf("%d %s", status, raw)
	}
	done := rig.store.completions[0]
	if done.Ref.StagingID != "stg_1" || done.Ref.BackendID != "be_1" || len(done.Metadata) != 2 || done.Metadata["color"] != "blue" || done.Metadata["owner"] != "ops|team" {
		t.Fatalf("complete got ref %+v metadata %v", done.Ref, done.Metadata)
	}
	// The same id serves the other calls of the upload: the metadata does not disturb the upload's own ids.
	part := rig.upload(wire.OpUploadPart)
	part.UploadID = reply.UploadID
	if status, raw = rig.call(wire.MultipartPart, wire.MultipartPartRequest{MultipartUpload: part, PartNumber: 1, Size: 5}); status != http.StatusOK || rig.store.linkRefs[0].BackendID != "be_1" {
		t.Fatalf("part with the sealed id: %d %s %+v", status, raw, rig.store.linkRefs)
	}
}

func TestMultipartCreate_MetadataOverTheLimitIsRefusedAndNothingIsStarted(t *testing.T) {
	rig := newMultipartRig(t)
	over := map[string]string{"k": strings.Repeat("v", wire.MaxUserMetadataBytes)}
	status, raw := rig.call(wire.MultipartCreate, wire.MultipartCreateRequest{AccessKeyID: "EXS3KEY", Grant: rig.grant(wire.OpCreateMultipart, mpKey), Bucket: mpBucket, Key: mpKey, Metadata: over})
	if status == http.StatusOK || !strings.Contains(string(raw), "MetadataTooLarge") {
		t.Fatalf("%d %s", status, raw)
	}
	rig.untouched(t, "over-limit metadata at create")
	// Hundreds of tiny entries are inside S3's 2 KB but would make the upload id too long to travel in a query.
	many := map[string]string{}
	for i := 0; i < 600; i++ {
		many[fmt.Sprintf("%03x", i)] = ""
	}
	if wire.CheckUserMetadata(many) != nil {
		t.Fatal("the many-entries case must be inside S3's own limit for this test to mean anything")
	}
	status, raw = rig.call(wire.MultipartCreate, wire.MultipartCreateRequest{AccessKeyID: "EXS3KEY", Grant: rig.grant(wire.OpCreateMultipart, mpKey), Bucket: mpBucket, Key: mpKey, Metadata: many})
	if status == http.StatusOK || !strings.Contains(string(raw), "MetadataTooLarge") {
		t.Fatalf("many tiny entries: %d %s", status, raw)
	}
	// Control: exactly at the limit is accepted.
	at := map[string]string{"k": strings.Repeat("v", wire.MaxUserMetadataBytes-1)}
	if status, raw = rig.call(wire.MultipartCreate, wire.MultipartCreateRequest{AccessKeyID: "EXS3KEY", Grant: rig.grant(wire.OpCreateMultipart, mpKey), Bucket: mpBucket, Key: mpKey, Metadata: at}); status != http.StatusOK {
		t.Fatalf("at the limit: %d %s", status, raw)
	}
}

func TestMultipartComplete_AnIdFromBeforeTheChangeCarriesNoMetadataAndStillCompletes(t *testing.T) {
	rig := newMultipartRig(t)
	status, raw := rig.call(wire.MultipartComplete, wire.MultipartCompleteRequest{MultipartUpload: rig.upload(wire.OpCompleteMultipart), Parts: []wire.PartRef{{Number: 1, ETag: "a"}}})
	if status != http.StatusOK || len(rig.store.completions) != 1 || rig.store.completions[0].Metadata != nil {
		t.Fatalf("%d %s %+v", status, raw, rig.store.completions)
	}
}

// An id whose carried metadata is not valid is no upload's id, whoever sealed it, and storage is not reached.
func TestMultipartCalls_AnUploadIdCarryingUnreadableOrOversizedMetadataIsNoSuchUpload(t *testing.T) {
	rig := newMultipartRig(t)
	for name, ref := range map[string]string{
		"not json":  "stg_1|be_1|{nope",
		"oversized": `stg_1|be_1|{"k":"` + strings.Repeat("v", wire.MaxUserMetadataBytes) + `"}`,
	} {
		upload := rig.upload(wire.OpCompleteMultipart)
		upload.UploadID = rig.uploadID(mpKey, ref, wire.MultipartTTL)
		status, raw := rig.call(wire.MultipartComplete, wire.MultipartCompleteRequest{MultipartUpload: upload, Parts: []wire.PartRef{{Number: 1, ETag: "a"}}})
		if status == http.StatusOK || !strings.Contains(string(raw), "NoSuchUpload") {
			t.Errorf("%s: %d %s", name, status, raw)
		}
	}
	rig.untouched(t, "an id with bad metadata")
	// Control: the same shape with valid metadata completes.
	upload := rig.upload(wire.OpCompleteMultipart)
	upload.UploadID = rig.uploadID(mpKey, `stg_1|be_1|{"k":"v"}`, wire.MultipartTTL)
	if status, raw := rig.call(wire.MultipartComplete, wire.MultipartCompleteRequest{MultipartUpload: upload, Parts: []wire.PartRef{{Number: 1, ETag: "a"}}}); status != http.StatusOK {
		t.Fatalf("control: %d %s", status, raw)
	}
}

func TestMultipartCreate_DefaultsTheContentTypeAndUsesThePlanOfTheProject(t *testing.T) {
	rig := newMultipartRig(t)
	gateway := NewS3GatewayHandler(rig.keys, rig.store).WithTiers(func(string) (string, error) { return "pro", nil })
	gateway.now = func() time.Time { return rig.now }
	router := chi.NewRouter()
	gateway.Routes(router)
	rig.router = router
	status, raw := rig.call(wire.MultipartCreate, wire.MultipartCreateRequest{AccessKeyID: "EXS3KEY", Grant: rig.grant(wire.OpCreateMultipart, mpKey), Bucket: mpBucket, Key: mpKey})
	if status != http.StatusOK {
		t.Fatalf("%d %s", status, raw)
	}
	if got := rig.store.created[0]; got != "proj-1|big.bin|"+defaultPutContent || rig.store.tiers[0] != "pro" {
		t.Fatalf("%q tier %q", got, rig.store.tiers[0])
	}
}

func TestMultipartCreate_ATierLookupThatFailsIsAnOutageAndStartsNothing(t *testing.T) {
	rig := newMultipartRig(t)
	gateway := NewS3GatewayHandler(rig.keys, rig.store).WithTiers(func(string) (string, error) { return "", errors.New("db down: password=hunter2") })
	gateway.now = func() time.Time { return rig.now }
	router := chi.NewRouter()
	gateway.Routes(router)
	rig.router = router
	status, raw := rig.call(wire.MultipartCreate, wire.MultipartCreateRequest{AccessKeyID: "EXS3KEY", Grant: rig.grant(wire.OpCreateMultipart, mpKey), Bucket: mpBucket, Key: mpKey})
	if status != http.StatusServiceUnavailable || bytes.Contains(raw, []byte("hunter2")) {
		t.Fatalf("%d %s", status, raw)
	}
	rig.untouched(t, "tier outage")
}

func TestMultipartCalls_AreRefusedBeforeStorageForAKeyWithoutWriteOrAWrongGrant(t *testing.T) {
	calls := map[string]struct {
		op   string
		body func(*multipartRig) any
	}{
		wire.MultipartCreate: {wire.OpCreateMultipart, func(m *multipartRig) any {
			return wire.MultipartCreateRequest{AccessKeyID: "EXS3KEY", Grant: m.grant(wire.OpCreateMultipart, mpKey), Bucket: mpBucket, Key: mpKey}
		}},
		wire.MultipartPart: {wire.OpUploadPart, func(m *multipartRig) any {
			return wire.MultipartPartRequest{MultipartUpload: m.upload(wire.OpUploadPart), PartNumber: 1, Size: 5}
		}},
		wire.MultipartComplete: {wire.OpCompleteMultipart, func(m *multipartRig) any {
			return wire.MultipartCompleteRequest{MultipartUpload: m.upload(wire.OpCompleteMultipart)}
		}},
		wire.MultipartAbort: {wire.OpAbortMultipart, func(m *multipartRig) any { return m.upload(wire.OpAbortMultipart) }},
		wire.MultipartParts: {wire.OpListParts, func(m *multipartRig) any {
			return wire.MultipartListRequest{MultipartUpload: m.upload(wire.OpListParts)}
		}},
	}
	for path, call := range calls {
		t.Run(path+" a read-only key", func(t *testing.T) {
			rig := newMultipartRig(t)
			rig.keys.key.Write = false
			status, raw := rig.call(path, call.body(rig))
			if body := errorOf(t, raw); status != http.StatusForbidden || body.Code != "AccessDenied" {
				t.Fatalf("%d %s", status, raw)
			}
			rig.untouched(t, "no write flag")
		})
		t.Run(path+" a grant of another operation", func(t *testing.T) {
			rig := newMultipartRig(t)
			body := call.body(rig)
			raw, _ := json.Marshal(body)
			var fields map[string]any
			_ = json.Unmarshal(raw, &fields)
			fields["grant"] = rig.grant(wire.OpGetObject, mpKey)
			status, out := rig.call(path, fields)
			if status != http.StatusForbidden {
				t.Fatalf("%d %s", status, out)
			}
			rig.untouched(t, "wrong grant")
		})
	}
}

func TestMultipartCalls_AnUploadIdFromAnotherKeyBucketOrTimeIsNoSuchUploadForAValidKey(t *testing.T) {
	ids := map[string]func(*multipartRig) string{
		"another key":          func(m *multipartRig) string { return m.uploadID("other.bin", "stg_1|be_1", wire.MultipartTTL) },
		"expired":              func(m *multipartRig) string { return m.uploadID(mpKey, "stg_1|be_1", -time.Second) },
		"a ref without a pipe": func(m *multipartRig) string { return m.uploadID(mpKey, "stg_1", wire.MultipartTTL) },
		"another key's secret": func(m *multipartRig) string {
			return wire.SealGrant(bytes.Repeat([]byte{9}, 32), wire.GrantClaims{KeyID: "EXS3KEY", Op: wire.OpMultipart, Bucket: mpBucket, Subject: mpKey, Ref: "stg_1|be_1", Expires: m.now.Add(wire.MultipartTTL).Unix()})
		},
		"forged": func(*multipartRig) string { return "AAAA.bbbb" },
		"empty":  func(*multipartRig) string { return "" },
	}
	for name, id := range ids {
		t.Run(name, func(t *testing.T) {
			rig := newMultipartRig(t)
			request := rig.upload(wire.OpAbortMultipart)
			request.UploadID = id(rig)
			status, raw := rig.call(wire.MultipartAbort, request)
			if body := errorOf(t, raw); status != http.StatusNotFound || body.Code != "NoSuchUpload" || body.Message != "the specified upload does not exist" {
				t.Fatalf("%d %s", status, raw)
			}
			rig.untouched(t, name)
		})
	}
}

// Control: the id is not what is refused for a key that may not write; that key
// is told nothing about uploads.
func TestMultipartCalls_AKeyWithoutWriteIsStillDeniedWhateverTheUploadId(t *testing.T) {
	for name, id := range map[string]string{"a real id": "", "a made-up id": "AAAA.bbbb"} {
		t.Run(name, func(t *testing.T) {
			rig := newMultipartRig(t)
			rig.keys.key.Write = false
			request := rig.upload(wire.OpAbortMultipart)
			if id != "" {
				request.UploadID = id
			}
			status, raw := rig.call(wire.MultipartAbort, request)
			if body := errorOf(t, raw); status != http.StatusForbidden || body.Code != "AccessDenied" {
				t.Fatalf("%d %s", status, raw)
			}
			rig.untouched(t, name)
		})
	}
}

func TestMultipartPart_LinksExactlyTheNumberAndSizeAsked(t *testing.T) {
	rig := newMultipartRig(t)
	status, raw := rig.call(wire.MultipartPart, wire.MultipartPartRequest{MultipartUpload: rig.upload(wire.OpUploadPart), PartNumber: 3, Size: 5242880})
	var reply wire.MultipartPartResponse
	if status != http.StatusOK || json.Unmarshal(raw, &reply) != nil {
		t.Fatalf("%d %s", status, raw)
	}
	if reply.URL != "http://store.internal/part" || reply.Headers["Content-Length"] != "5242880" {
		t.Fatalf("%+v", reply)
	}
	if rig.store.linked[0] != 3 || rig.store.linkSizes[0] != 5242880 || rig.store.linkRefs[0] != (storagesvc.MultipartRef{StagingID: "stg_1", BackendID: "be_1"}) {
		t.Fatalf("storage got part %v size %v ref %v", rig.store.linked, rig.store.linkSizes, rig.store.linkRefs)
	}
}

func TestMultipartCalls_StorageFaultsKeepTheirS3Meaning(t *testing.T) {
	cases := map[string]struct {
		err    error
		status int
		code   string
	}{
		"no such upload": {storagesvc.ErrNoSuchUpload, http.StatusNotFound, "NoSuchUpload"},
		"too many links": {storagesvc.ErrTooManyPartLinks, http.StatusServiceUnavailable, "SlowDown"},
		"too large":      {storagesvc.ErrEntityTooLarge, http.StatusBadRequest, "EntityTooLarge"},
		"outage":         {errors.New("store down: secret=hunter2"), http.StatusServiceUnavailable, "ServiceUnavailable"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			rig := newMultipartRig(t)
			rig.store.err = c.err
			rig.store.page = &storagesvc.S3PartsPage{}
			for path, body := range map[string]any{
				wire.MultipartCreate:   wire.MultipartCreateRequest{AccessKeyID: "EXS3KEY", Grant: rig.grant(wire.OpCreateMultipart, mpKey), Bucket: mpBucket, Key: mpKey},
				wire.MultipartPart:     wire.MultipartPartRequest{MultipartUpload: rig.upload(wire.OpUploadPart), PartNumber: 1, Size: 1},
				wire.MultipartComplete: wire.MultipartCompleteRequest{MultipartUpload: rig.upload(wire.OpCompleteMultipart)},
				wire.MultipartAbort:    rig.upload(wire.OpAbortMultipart),
				wire.MultipartParts:    wire.MultipartListRequest{MultipartUpload: rig.upload(wire.OpListParts)},
			} {
				status, raw := rig.call(path, body)
				if got := errorOf(t, raw); status != c.status || got.Code != c.code || bytes.Contains(raw, []byte("hunter2")) {
					t.Errorf("%s: %d %s", path, status, raw)
				}
			}
		})
	}
}

func TestMultipartComplete_JoinsTheListedPartsAsTheKeysOwnObject(t *testing.T) {
	rig := newMultipartRig(t)
	status, raw := rig.call(wire.MultipartComplete, wire.MultipartCompleteRequest{MultipartUpload: rig.upload(wire.OpCompleteMultipart), Parts: []wire.PartRef{{Number: 1, ETag: "a"}, {Number: 2, ETag: "b"}}})
	var reply wire.PutDoneResponse
	if status != http.StatusOK || json.Unmarshal(raw, &reply) != nil || reply.ETag != "joined-1" {
		t.Fatalf("%d %s", status, raw)
	}
	done := rig.store.completions[0]
	if done.Key != mpKey || done.Ref.StagingID != "stg_1" || done.Ref.BackendID != "be_1" || len(done.Parts) != 2 || done.Parts[1] != (storagesvc.S3Part{Number: 2, ETag: "b"}) {
		t.Fatalf("%+v", done)
	}
	if rig.store.owners[0] != s3OwnerPrefix+"k1" {
		t.Fatalf("owner %q", rig.store.owners[0])
	}
}

func TestMultipartComplete_AClientThatHangsUpDoesNotAbortTheJoin(t *testing.T) {
	rig := newMultipartRig(t)
	raw, _ := json.Marshal(wire.MultipartCompleteRequest{MultipartUpload: rig.upload(wire.OpCompleteMultipart)})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	watcher := &completeWatcher{scriptedMultipart: rig.store}
	gateway := NewS3GatewayHandler(rig.keys, watcher)
	gateway.now = func() time.Time { return rig.now }
	router := chi.NewRouter()
	gateway.Routes(router)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, wire.Path+wire.MultipartComplete, bytes.NewReader(raw)).WithContext(ctx))
	if rec.Code != http.StatusOK || !watcher.ran || watcher.cancelled {
		t.Fatalf("%d ran=%v cancelled=%v", rec.Code, watcher.ran, watcher.cancelled)
	}
}

type completeWatcher struct {
	*scriptedMultipart
	ran, cancelled bool
}

func (c *completeWatcher) S3CompleteMultipart(ctx context.Context, p, b, tier, owner string, done storagesvc.S3Completion) (*storagesvc.S3Object, error) {
	c.ran, c.cancelled = true, ctx.Err() != nil
	return c.scriptedMultipart.S3CompleteMultipart(ctx, p, b, tier, owner, done)
}

func TestMultipartAbort_EndsOnlyTheUploadTheIdNames(t *testing.T) {
	rig := newMultipartRig(t)
	status, raw := rig.call(wire.MultipartAbort, rig.upload(wire.OpAbortMultipart))
	if status != http.StatusOK || string(bytes.TrimSpace(raw)) != "{}" {
		t.Fatalf("%d %s", status, raw)
	}
	if len(rig.store.aborted) != 1 || rig.store.aborted[0] != (storagesvc.MultipartRef{StagingID: "stg_1", BackendID: "be_1"}) {
		t.Fatalf("%v", rig.store.aborted)
	}
}

func TestMultipartParts_ListsPagesAndPassesTheCursorThrough(t *testing.T) {
	rig := newMultipartRig(t)
	rig.store.page = &storagesvc.S3PartsPage{Parts: []storagesvc.S3PartInfo{{Number: 4, ETag: "e4", Size: 9, LastModified: 1_700_000_000}}, Truncated: true, NextAfter: 4}
	status, raw := rig.call(wire.MultipartParts, wire.MultipartListRequest{MultipartUpload: rig.upload(wire.OpListParts), After: 3, MaxParts: 1})
	var reply wire.MultipartListResponse
	if status != http.StatusOK || json.Unmarshal(raw, &reply) != nil {
		t.Fatalf("%d %s", status, raw)
	}
	if rig.store.listed[0] != [2]int32{3, 1} || !reply.Truncated || reply.NextAfter != 4 || len(reply.Parts) != 1 {
		t.Fatalf("%v %+v", rig.store.listed, reply)
	}
	if p := reply.Parts[0]; p.Number != 4 || p.ETag != "e4" || p.Size != 9 || !p.LastModified.Equal(time.Unix(1_700_000_000, 0)) {
		t.Fatalf("%+v", p)
	}
}

// A storage that cannot run multipart answers NotImplemented on every call.
func TestMultipartCalls_AStorageWithoutMultipartIsNotImplemented(t *testing.T) {
	rig := newMultipartRig(t)
	gateway := NewS3GatewayHandler(rig.keys, &fakeGatewayStorage{})
	gateway.now = func() time.Time { return rig.now }
	router := chi.NewRouter()
	gateway.Routes(router)
	rig.router = router
	for _, path := range []string{wire.MultipartCreate, wire.MultipartPart, wire.MultipartComplete, wire.MultipartAbort, wire.MultipartParts} {
		status, raw := rig.call(path, rig.upload(wire.OpAbortMultipart))
		if body := errorOf(t, raw); status != http.StatusNotImplemented || body.Code != "NotImplemented" {
			t.Errorf("%s: %d %s", path, status, raw)
		}
	}
}

func TestMultipartCalls_AMalformedBodyIsRefusedBeforeAnyKeyLookup(t *testing.T) {
	rig := newMultipartRig(t)
	rec := httptest.NewRecorder()
	rig.router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, wire.Path+wire.MultipartPart, bytes.NewReader([]byte("{not json"))))
	if rec.Code != http.StatusBadRequest || len(rig.keys.accessed) != 0 {
		t.Fatalf("%d accessed=%v", rec.Code, rig.keys.accessed)
	}
}
