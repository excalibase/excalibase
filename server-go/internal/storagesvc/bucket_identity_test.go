package storagesvc

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

// EXC-404 follow-up, finding 1 — a presigned PUT stays valid for its whole
// TTL and cannot be revoked. If the object-store prefix is derived from the
// bucket NAME, deleting a bucket and re-creating it under the same name hands
// that outstanding URL a write into the new bucket's space: bytes nobody
// catalogued or billed, inside someone's live bucket, and the emptiness check
// that guarded the delete has already passed.
//
// The prefix therefore has to come from the bucket's immutable id.

// newEmptyStoreService wires a service whose blob plane reports an empty
// bucket and accepts deletes, so bucket lifecycle can be driven end to end.
func newEmptyStoreService(t *testing.T, store BucketStore) *Service {
	t.Helper()
	r2 := newStubbedR2(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"></ListBucketResult>`))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	svc := newLinkedService(store, r2, nil)
	svc.SetLinkSigner(testSigner(t, time.Now()))
	return svc
}

func TestService_ObjectKeysAreNamespacedByBucketIdentityNotName(t *testing.T) {
	store := newMemStore()
	svc := newEmptyStoreService(t, store)
	ctx := context.Background()

	first, err := svc.CreateBucket(ctx, testProjX, CreateBucketRequest{Name: "assets"})
	if err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	outstanding, err := svc.SignUploadURL(ctx, testProjX, "assets", "FREE", UploadURLRequest{
		Key: "payload", MimeType: "image/png", Size: 10,
	})
	if err != nil {
		t.Fatalf("SignUploadURL: %v", err)
	}

	if err := svc.DeleteBucket(ctx, testProjX, "assets"); err != nil {
		t.Fatalf("DeleteBucket: %v", err)
	}
	second, err := svc.CreateBucket(ctx, testProjX, CreateBucketRequest{Name: "assets"})
	if err != nil {
		t.Fatalf("re-create bucket: %v", err)
	}
	if first.ID == second.ID {
		t.Fatal("a re-created bucket must be a new identity")
	}
	reissued, err := svc.SignUploadURL(ctx, testProjX, "assets", "FREE", UploadURLRequest{
		Key: "payload", MimeType: "image/png", Size: 10,
	})
	if err != nil {
		t.Fatalf("SignUploadURL after re-create: %v", err)
	}

	// The link issued for the deleted bucket names the bucket by its name, and
	// the name now belongs to a new bucket. The link's signature covers the old
	// bucket's id, so it opens nothing in the new one.
	oldLink := parseLink(t, outstanding.URL)
	err = svc.ReceiveUpload(ctx, testProjX, "assets", UploadLinkBody{
		UploadID: oldLink.last, MimeType: oldLink.query.Get("type"), Size: 10,
		Exp: oldLink.query.Get("exp"), Sig: oldLink.query.Get("sig"), Body: strings.NewReader("0123456789"),
	})
	if !errors.Is(err, ErrObjectNotFound) {
		t.Fatalf("the link issued for the deleted bucket was accepted by the new one: %v", err)
	}
	newLink := parseLink(t, reissued.URL)
	if oldLink.query.Get("sig") == newLink.query.Get("sig") {
		t.Fatal("a re-created bucket must sign differently")
	}
	for _, link := range []string{outstanding.URL, reissued.URL} {
		if strings.Contains(link, first.ID) || strings.Contains(link, second.ID) {
			t.Errorf("a link must not name the internal bucket id: %s", link)
		}
	}
}

// The same identity has to run through every path that touches the blob
// plane, or one of them re-opens the hole.
func TestService_AllBlobPathsUseBucketIdentity(t *testing.T) {
	store := newMemStore()
	svc := newEmptyStoreService(t, store)
	ctx := context.Background()
	bucket, err := svc.CreateBucket(ctx, testProjX, CreateBucketRequest{Name: "assets", Public: true})
	if err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}

	download, err := svc.SignDownloadURL(ctx, testProjX, "assets", "a.png")
	if err != nil {
		t.Fatalf("SignDownloadURL: %v", err)
	}
	if strings.Contains(download.URL, bucket.ID) {
		t.Errorf("public URL must not carry the internal bucket id: %s", download.URL)
	}
	if !strings.HasSuffix(download.URL, "/storage/v1/object/public/"+testProjX+"/assets/a.png") {
		t.Errorf("public URL should name the project, the bucket's name and the key: %s", download.URL)
	}

	storeKey, _, err := svc.StartResumableUpload(ctx, testProjX, "assets", "FREE", UploadURLRequest{
		Key: "clip.mp4", MimeType: "video/mp4", Size: 10,
	})
	if err != nil {
		t.Fatalf("StartResumableUpload: %v", err)
	}
	if !strings.Contains(storeKey, bucket.ID) {
		t.Errorf("resumable upload key should carry the bucket id: %s", storeKey)
	}
}
