package storagesvc

import (
	"context"
	"errors"
	"testing"
)

var errBucketsDown = errors.New("connection refused")

type unreadableBuckets struct{ BucketStore }

func (unreadableBuckets) GetBucket(context.Context, string, string) (*Bucket, error) {
	return nil, errBucketsDown
}

// EXC-1422: a bucket that could not be read says nothing about the link.
func TestAnUploadLinkIsNotSaidToBeGoneWhenTheBucketCannotBeRead(t *testing.T) {
	f := newLinkedFixture(t)
	out, up := f.upload(t, 10)
	working := f.svc.store
	f.svc.store = unreadableBuckets{working}
	err := f.svc.ReceiveUpload(context.Background(), testProjX, "files", up)
	if errors.Is(err, ErrObjectNotFound) || !errors.Is(err, errBucketsDown) {
		t.Fatalf("got %v, want the failed read", err)
	}
	if f.blobs.has(testProjX, f.bucket.ID, stagingObjectKey(out.UploadID)) {
		t.Fatal("bytes were stored for a bucket nobody could read")
	}
	forged := up
	forged.Sig = "forged"
	if err := f.svc.ReceiveUpload(context.Background(), testProjX, "files", forged); !errors.Is(err, errBucketsDown) {
		t.Fatalf("a forged link: got %v, want the failed read and no verdict on the link", err)
	}
	if f.blobs.has(testProjX, f.bucket.ID, stagingObjectKey(out.UploadID)) {
		t.Fatal("a forged link stored bytes")
	}
	f.svc.store = working
	if err := f.svc.ReceiveUpload(context.Background(), testProjX, "files", up); err != nil {
		t.Fatalf("the same link with the database back: %v", err)
	}
}

func TestAnUploadLinkOfABucketThatIsGoneOrGoingIsNotFound(t *testing.T) {
	f := newLinkedFixture(t)
	_, up := f.upload(t, 10)
	if err := f.svc.ReceiveUpload(context.Background(), testProjX, "missing", up); !errors.Is(err, ErrObjectNotFound) {
		t.Errorf("a bucket that is not there: %v", err)
	}
	bucket, err := f.svc.store.GetBucket(context.Background(), testProjX, "files")
	if err != nil {
		t.Fatal(err)
	}
	bucket.Status = BucketStatusDeleting
	f.svc.store = fixedBucket{f.svc.store, bucket}
	if err := f.svc.ReceiveUpload(context.Background(), testProjX, "files", up); !errors.Is(err, ErrObjectNotFound) {
		t.Errorf("a bucket being deleted: %v", err)
	}
}

type fixedBucket struct {
	BucketStore
	bucket *Bucket
}

func (b fixedBucket) GetBucket(context.Context, string, string) (*Bucket, error) {
	return b.bucket, nil
}
