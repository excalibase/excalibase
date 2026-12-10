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
		"an empty object":                 {S3PutRequest{Key: "a.png", MimeType: "image/png", Size: 0}, nil},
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
	accepted, err := f.svc.S3ConfirmPut(ctx, testProjX, "photos", "FREE", "s3key:k1", "dir/a.txt", ticket.UploadID)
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
	if _, err := f.svc.S3ConfirmPut(ctx, testProjX, "photos", "FREE", "o", "a.txt", "upl_never"); !errors.Is(err, ErrObjectNotFound) {
		t.Fatalf("an unstaged upload: %v", err)
	}
	f.store.put(testProjX, f.bucket.ID, stagingObjectKey("upl_big"), 50, "text/plain")
	if _, err := f.svc.S3ConfirmPut(ctx, testProjX, "photos", "FREE", "o", "a.txt", "upl_big"); err == nil {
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
	if _, err := f.svc.S3ConfirmPut(ctx, testProjX, "photos", "FREE", "o", "k2", "upl_old"); err != nil {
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
			_, errs[i] = f.svc.S3ConfirmPut(ctx, testProjX, "photos", "FREE", "o", c[0], c[1])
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
