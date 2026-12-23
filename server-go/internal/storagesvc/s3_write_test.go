package storagesvc

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func (f *fakeObjectStore) InternalSignedPutURL(_ context.Context, projectID, bucketID, key, _ string, _ int64, _ time.Duration) (string, error) {
	return "http://internal/" + fakeStoreKey(projectID, bucketID, key), nil
}

type s3WriteFixture struct {
	svc    *Service
	store  *fakeObjectStore
	bucket *Bucket
}

func newS3WriteFixture(t *testing.T, create CreateBucketRequest, quota map[string]int64) *s3WriteFixture {
	t.Helper()
	store := newFakeObjectStore()
	svc := NewServiceWithObjectStore(newMemStore(), store, quota)
	create.Name = "photos"
	bucket, err := svc.CreateBucket(context.Background(), testProjX, create)
	if err != nil {
		t.Fatal(err)
	}
	return &s3WriteFixture{svc: svc, store: store, bucket: bucket}
}

func TestS3BeginPut_RefusesWhatTheBucketAndTheQuotaRefuse(t *testing.T) {
	f := newS3WriteFixture(t, CreateBucketRequest{FileSizeLimit: 100, AllowedMimeTypes: []string{"image/png"}}, map[string]int64{"free": 150})
	ctx := context.Background()
	for name, c := range map[string]struct {
		req  S3PutRequest
		want error
	}{
		"over the bucket's size cap":      {S3PutRequest{Key: "a.png", MimeType: "image/png", Size: 101}, ErrEntityTooLarge},
		"over what one copy can move":     {S3PutRequest{Key: "a.png", MimeType: "image/png", Size: MaxSingleCopyBytes + 1}, ErrEntityTooLarge},
		"a type the bucket does not take": {S3PutRequest{Key: "a.txt", MimeType: "text/plain", Size: 10}, nil},
		"a negative length":               {S3PutRequest{Key: "a.png", MimeType: "image/png", Size: -1}, nil},
		"a key under the staging area":    {S3PutRequest{Key: ".staging/upl_x", MimeType: "image/png", Size: 10}, nil},
	} {
		_, err := f.svc.S3BeginPut(ctx, testProjX, "photos", "FREE", c.req)
		var invalid *ValidationError
		if err == nil || (c.want != nil && !errors.Is(err, c.want)) || (c.want == nil && !errors.As(err, &invalid)) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if _, err := f.svc.S3BeginPut(ctx, "other-project", "photos", "FREE", S3PutRequest{Key: "a.png", MimeType: "image/png", Size: 10}); !errors.Is(err, ErrBucketNotFound) {
		t.Errorf("another project's bucket: %v", err)
	}
}

func TestS3Put_StagesThenRecordsOnlyOnConfirmAndChargesTheQuota(t *testing.T) {
	f := newS3WriteFixture(t, CreateBucketRequest{}, map[string]int64{"free": 100})
	ctx := context.Background()
	ticket, err := f.svc.S3BeginPut(ctx, testProjX, "photos", "FREE", S3PutRequest{Key: "dir/a.txt", MimeType: "text/plain; charset=utf-8", Size: 60})
	if err != nil {
		t.Fatal(err)
	}
	if ticket.Headers["Content-Type"] != "text/plain" || ticket.Headers["Content-Length"] != "60" || !strings.Contains(ticket.URL, ".staging/"+ticket.UploadID) {
		t.Fatalf("ticket = %+v", ticket)
	}
	if _, err := f.svc.S3Stat(ctx, testProjX, "photos", "dir/a.txt"); !errors.Is(err, ErrObjectNotFound) {
		t.Fatalf("recorded before confirm: %v", err)
	}
	f.store.put(testProjX, f.bucket.ID, stagingObjectKey(ticket.UploadID), 60, "text/plain")
	accepted, err := f.svc.S3ConfirmPut(ctx, testProjX, "photos", "FREE", "s3key:k1", S3PutDone{Key: "dir/a.txt", UploadID: ticket.UploadID})
	if err != nil || accepted.Size != 60 || accepted.Key != "dir/a.txt" {
		t.Fatalf("confirm = %+v, %v", accepted, err)
	}
	if _, err := f.svc.S3Stat(ctx, testProjX, "photos", "dir/a.txt"); err != nil {
		t.Fatalf("not recorded after confirm: %v", err)
	}
	if _, err := f.svc.S3BeginPut(ctx, testProjX, "photos", "FREE", S3PutRequest{Key: "b.txt", MimeType: "text/plain", Size: 60}); err == nil {
		t.Fatal("a second 60 bytes went past a 100 byte quota")
	}
}

func TestS3ConfirmPut_RefusesAnUploadNobodyStagedAndAnOversizedOne(t *testing.T) {
	f := newS3WriteFixture(t, CreateBucketRequest{FileSizeLimit: 10}, nil)
	ctx := context.Background()
	if _, err := f.svc.S3ConfirmPut(ctx, testProjX, "photos", "FREE", "o", S3PutDone{Key: "a.txt", UploadID: "upl_never"}); !errors.Is(err, ErrObjectNotFound) {
		t.Fatalf("an unstaged upload: %v", err)
	}
	f.store.put(testProjX, f.bucket.ID, stagingObjectKey("upl_big"), 50, "text/plain")
	if _, err := f.svc.S3ConfirmPut(ctx, testProjX, "photos", "FREE", "o", S3PutDone{Key: "a.txt", UploadID: "upl_big"}); err == nil {
		t.Fatal("staged bytes past the bucket's cap were accepted")
	}
	if f.store.has(testProjX, f.bucket.ID, stagingObjectKey("upl_big")) {
		t.Fatal("refused bytes were left staged")
	}
}

func TestS3DiscardPutAndDelete(t *testing.T) {
	f := newS3WriteFixture(t, CreateBucketRequest{}, nil)
	ctx := context.Background()
	f.store.put(testProjX, f.bucket.ID, stagingObjectKey("upl_1"), 5, "text/plain")
	if err := f.svc.S3DiscardPut(ctx, testProjX, "photos", "upl_1"); err != nil || f.store.has(testProjX, f.bucket.ID, stagingObjectKey("upl_1")) {
		t.Fatalf("discard: %v", err)
	}
	if err := f.svc.S3Delete(ctx, testProjX, "photos", "never-there.txt"); err != nil {
		t.Fatalf("deleting a missing key: %v", err)
	}
	if err := f.svc.S3Delete(ctx, testProjX, "nobucket", "a"); !errors.Is(err, ErrBucketNotFound) {
		t.Fatalf("deleting from a missing bucket: %v", err)
	}
	if err := f.svc.S3Delete(ctx, testProjX, "photos", "../x"); err == nil {
		t.Fatal("a traversal key was accepted")
	}
}

// Two puts of one project that each fit the quota alone but not together must
// not both reach the store: the one the quota refuses may not leave its bytes
// on the key, and the stored bytes are exactly the charged bytes.
func TestS3ConfirmPut_ParallelPutsNeverStoreBytesTheQuotaRefused(t *testing.T) {
	f := newS3WriteFixture(t, CreateBucketRequest{}, map[string]int64{"free": 100})
	ctx := context.Background()
	// k2 already exists, so its put is an overwrite.
	f.store.put(testProjX, f.bucket.ID, stagingObjectKey("upl_old"), 1, "text/plain")
	if _, err := f.svc.S3ConfirmPut(ctx, testProjX, "photos", "FREE", "o", S3PutDone{Key: "k2", UploadID: "upl_old"}); err != nil {
		t.Fatal(err)
	}
	// Both confirms wait at the copy for the other; a service that lets them
	// overlap has both pass the quota check before either records.
	var arrived sync.WaitGroup
	arrived.Add(2)
	f.store.copyHook = func() {
		arrived.Done()
		done := make(chan struct{})
		go func() { arrived.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(150 * time.Millisecond):
		}
	}
	for _, id := range []string{"upl_a", "upl_b"} {
		f.store.put(testProjX, f.bucket.ID, stagingObjectKey(id), 80, "text/plain")
	}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, c := range [][2]string{{"k1", "upl_a"}, {"k2", "upl_b"}} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = f.svc.S3ConfirmPut(ctx, testProjX, "photos", "FREE", "o", S3PutDone{Key: c[0], UploadID: c[1]})
		}()
	}
	wg.Wait()
	succeeded := 0
	for _, err := range errs {
		if err == nil {
			succeeded++
		}
	}
	if succeeded != 1 {
		t.Fatalf("exactly one 80 byte put fits a 100 byte quota, %d were accepted: %v", succeeded, errs)
	}
	used, _ := f.svc.store.GetQuotaBytes(ctx, testProjX)
	var stored int64
	for _, key := range []string{"k1", "k2"} {
		if f.store.has(testProjX, f.bucket.ID, key) {
			stored += f.store.size(testProjX, f.bucket.ID, key)
		}
	}
	if stored != used {
		t.Fatalf("the store holds %d bytes but the quota charged %d", stored, used)
	}
}

// An empty file is a file: any S3 store takes it, and `aws s3 cp` of one must
// work. The ticket pins a length of zero, and the bucket's rules still apply.
func TestS3BeginPut_AcceptsAnEmptyObject(t *testing.T) {
	f := newS3WriteFixture(t, CreateBucketRequest{AllowedMimeTypes: []string{"text/plain"}}, map[string]int64{"free": 10})
	ctx := context.Background()
	ticket, err := f.svc.S3BeginPut(ctx, testProjX, "photos", "FREE", S3PutRequest{Key: "empty.txt", MimeType: "text/plain", Size: 0})
	if err != nil {
		t.Fatalf("an empty object was refused: %v", err)
	}
	if ticket.Headers["Content-Length"] != "0" {
		t.Fatalf("the ticket must pin a length of zero: %+v", ticket.Headers)
	}
	// What an empty object does not get past: the bucket's type list.
	if _, err := f.svc.S3BeginPut(ctx, testProjX, "photos", "FREE", S3PutRequest{Key: "empty.png", MimeType: "image/png", Size: 0}); err == nil {
		t.Fatal("an empty object of a type the bucket refuses was accepted")
	}
}

func TestS3ConfirmPut_RecordsAnEmptyObjectAndChargesZero(t *testing.T) {
	f := newS3WriteFixture(t, CreateBucketRequest{}, map[string]int64{"free": 10})
	ctx := context.Background()
	// A quota that is exactly used up still takes an object that costs nothing.
	f.store.put(testProjX, f.bucket.ID, stagingObjectKey("upl_full"), 10, "text/plain")
	if _, err := f.svc.S3ConfirmPut(ctx, testProjX, "photos", "FREE", "o", S3PutDone{Key: "full.txt", UploadID: "upl_full"}); err != nil {
		t.Fatal(err)
	}
	f.store.put(testProjX, f.bucket.ID, stagingObjectKey("upl_e"), 0, "text/plain")
	accepted, err := f.svc.S3ConfirmPut(ctx, testProjX, "photos", "FREE", "o", S3PutDone{Key: "empty.txt", UploadID: "upl_e"})
	if err != nil {
		t.Fatalf("an empty staged object was refused: %v", err)
	}
	if accepted.Size != 0 || accepted.ETag == "" || accepted.ETag == `""` {
		t.Fatalf("accepted = %+v", accepted)
	}
	stat, err := f.svc.S3Stat(ctx, testProjX, "photos", "empty.txt")
	if err != nil || stat.Size != 0 {
		t.Fatalf("stat = %+v, %v", stat, err)
	}
	used, err := f.svc.store.GetQuotaBytes(ctx, testProjX)
	if err != nil || used != 10 {
		t.Fatalf("an empty object was charged: used %d, %v", used, err)
	}
	if err := f.svc.S3Delete(ctx, testProjX, "photos", "empty.txt"); err != nil {
		t.Fatalf("deleting an empty object: %v", err)
	}
}

// A length below zero is never a length: the staged bytes are read back, so a
// store that reports one is refused rather than recorded.
func TestEnforceObjectLimits_RefusesANegativeSize(t *testing.T) {
	f := newS3WriteFixture(t, CreateBucketRequest{}, nil)
	if err := f.svc.enforceObjectLimits(context.Background(), testProjX, "FREE", f.bucket, -1, "text/plain"); err == nil {
		t.Fatal("a negative size was accepted")
	}
}

// Controls: a link a customer holds cannot pin a length of zero (the signer
// binds content-length only above zero), so Studio's and tus's uploads keep
// refusing an empty declaration.
func TestSignUploadURL_StillRefusesAnEmptyObjectForStudio(t *testing.T) {
	f := newS3WriteFixture(t, CreateBucketRequest{}, nil)
	ctx := context.Background()
	for name, size := range map[string]int64{"empty": 0, "negative": -1} {
		if _, err := f.svc.SignUploadURL(ctx, testProjX, "photos", "FREE", UploadURLRequest{Key: "e.txt", MimeType: "text/plain", Size: size}); err == nil {
			t.Errorf("%s: a customer link was signed", name)
		}
	}
}

func TestStartResumableUpload_StillRefusesAnEmptyObject(t *testing.T) {
	f := newS3WriteFixture(t, CreateBucketRequest{}, nil)
	if _, _, err := f.svc.StartResumableUpload(context.Background(), testProjX, "photos", "FREE", UploadURLRequest{Key: "e.txt", MimeType: "text/plain", Size: 0}); err == nil {
		t.Fatal("an empty resumable upload was accepted")
	}
}

// An S3 put's user metadata is recorded with the object it accepts, and a later put replaces it, whether it carries
// metadata or not, as a put replaces the bytes (EXC-1106).
func TestS3ConfirmPut_RecordsUserMetadataAndALaterPutReplacesIt(t *testing.T) {
	f := newS3WriteFixture(t, CreateBucketRequest{}, nil)
	ctx := context.Background()
	put := func(upload string, metadata map[string]string) {
		t.Helper()
		f.store.put(testProjX, f.bucket.ID, stagingObjectKey(upload), 3, "text/plain")
		if _, err := f.svc.S3ConfirmPut(ctx, testProjX, "photos", "FREE", "o", S3PutDone{Key: "m.txt", UploadID: upload, Metadata: metadata}); err != nil {
			t.Fatal(err)
		}
	}
	read := func() map[string]string {
		t.Helper()
		stat, err := f.svc.S3Stat(ctx, testProjX, "photos", "m.txt")
		if err != nil {
			t.Fatal(err)
		}
		return stat.UserMetadata
	}
	put("upl_1", map[string]string{"color": "blue"})
	if got := read(); got["color"] != "blue" || len(got) != 1 {
		t.Fatalf("metadata after the first put: %v", got)
	}
	put("upl_2", map[string]string{"size": "xl"})
	if got := read(); got["size"] != "xl" || len(got) != 1 {
		t.Fatalf("a put must replace the metadata, got %v", got)
	}
	put("upl_3", nil)
	if got := read(); len(got) != 0 {
		t.Fatalf("a put with no metadata must clear it, got %v", got)
	}
}
