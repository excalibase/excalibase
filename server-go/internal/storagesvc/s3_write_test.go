package storagesvc

import (
	"context"
	"errors"
	"strings"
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
