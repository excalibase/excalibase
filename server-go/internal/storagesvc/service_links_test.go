package storagesvc

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

// linkedFixture is a service on the fake store with one private bucket.
type linkedFixture struct {
	svc    *Service
	blobs  *fakeObjectStore
	bucket *Bucket
	now    time.Time
}

func newLinkedFixture(t *testing.T) *linkedFixture {
	t.Helper()
	blobs := newFakeObjectStore()
	svc := NewServiceWithObjectStore(newMemStore(), blobs, nil)
	now := time.Now()
	svc.SetLinkSigner(testSigner(t, now))
	bucket, err := svc.CreateBucket(context.Background(), testProjX, CreateBucketRequest{Name: "files"})
	if err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	return &linkedFixture{svc: svc, blobs: blobs, bucket: bucket, now: now}
}

func (f *linkedFixture) upload(t *testing.T, size int) (*UploadURLResponse, UploadLinkBody) {
	t.Helper()
	out, err := f.svc.SignUploadURL(context.Background(), testProjX, "files", "FREE", UploadURLRequest{Key: "a.bin", MimeType: "application/octet-stream", Size: int64(size)})
	if err != nil {
		t.Fatalf("SignUploadURL: %v", err)
	}
	link := parseLink(t, out.URL)
	return out, UploadLinkBody{
		UploadID: link.last, MimeType: link.query.Get("type"), Size: int64(size),
		Exp: link.query.Get("exp"), Sig: link.query.Get("sig"), Body: bytes.NewReader(bytes.Repeat([]byte("x"), size)),
	}
}

func TestReceiveUploadStoresTheBodyOnTheStagingKeyOnly(t *testing.T) {
	f := newLinkedFixture(t)
	out, up := f.upload(t, 100)
	if err := f.svc.ReceiveUpload(context.Background(), testProjX, "files", up); err != nil {
		t.Fatalf("ReceiveUpload: %v", err)
	}
	if !f.blobs.has(testProjX, f.bucket.ID, stagingObjectKey(out.UploadID)) {
		t.Fatal("the bytes must land on the upload's staging key")
	}
	if f.blobs.has(testProjX, f.bucket.ID, "a.bin") {
		t.Fatal("the object's own key must wait for the confirm")
	}
	obj, err := f.svc.ConfirmUpload(context.Background(), testProjX, "files", "FREE", "u", ConfirmUploadRequest{Key: "a.bin", UploadID: out.UploadID})
	if err != nil || obj.Size != 100 {
		t.Fatalf("confirm after a link upload: %v %+v", err, obj)
	}
}

func TestReceiveUploadRefusesABodyOfAnotherLengthAndLeavesNothing(t *testing.T) {
	for name, body := range map[string]int{"shorter": 99, "longer": 101} {
		f := newLinkedFixture(t)
		out, up := f.upload(t, 100)
		up.Body = bytes.NewReader(bytes.Repeat([]byte("x"), body))
		err := f.svc.ReceiveUpload(context.Background(), testProjX, "files", up)
		var invalid *ValidationError
		if !errors.As(err, &invalid) {
			t.Errorf("%s body: got %v, want a validation refusal", name, err)
		}
		if f.blobs.has(testProjX, f.bucket.ID, stagingObjectKey(out.UploadID)) {
			t.Errorf("%s body: the refused bytes were left in the store", name)
		}
	}
}

func TestReceiveUploadRefusesAnyChangedField(t *testing.T) {
	cases := map[string]func(*UploadLinkBody){
		"size":    func(u *UploadLinkBody) { u.Size = 101; u.Body = bytes.NewReader(bytes.Repeat([]byte("x"), 101)) },
		"type":    func(u *UploadLinkBody) { u.MimeType = "text/html" },
		"upload":  func(u *UploadLinkBody) { u.UploadID = "upl_other" },
		"expiry":  func(u *UploadLinkBody) { u.Exp = "4000000000" },
		"sig":     func(u *UploadLinkBody) { u.Sig = "AAAA" },
		"no sig":  func(u *UploadLinkBody) { u.Sig = "" },
		"no size": func(u *UploadLinkBody) { u.Size = 0 },
	}
	for name, mutate := range cases {
		f := newLinkedFixture(t)
		_, up := f.upload(t, 100)
		mutate(&up)
		if err := f.svc.ReceiveUpload(context.Background(), testProjX, "files", up); !errors.Is(err, ErrObjectNotFound) {
			t.Errorf("%s: got %v, want the uniform not-found", name, err)
		}
		if keys, _ := f.blobs.ListKeysWithPrefix(context.Background(), "projects/", 10); len(keys) != 0 {
			t.Errorf("%s: a refused link stored %v", name, keys)
		}
	}
}

func TestReceiveUploadRefusesAnExpiredLink(t *testing.T) {
	f := newLinkedFixture(t)
	_, up := f.upload(t, 10)
	f.svc.links.now = func() time.Time { return f.now.Add(uploadURLTTL + time.Second) }
	if err := f.svc.ReceiveUpload(context.Background(), testProjX, "files", up); !errors.Is(err, ErrObjectNotFound) {
		t.Fatalf("an expired link took a body: %v", err)
	}
}

func TestReceiveUploadRefusesABucketBeingDeleted(t *testing.T) {
	f := newLinkedFixture(t)
	_, up := f.upload(t, 10)
	if err := f.svc.store.SetBucketStatus(context.Background(), testProjX, "files", BucketStatusDeleting); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.ReceiveUpload(context.Background(), testProjX, "files", up); !errors.Is(err, ErrObjectNotFound) {
		t.Fatalf("an upload went into a bucket being deleted: %v", err)
	}
}

func TestReceiveUploadBoundsTheUploadsInFlight(t *testing.T) {
	f := newLinkedFixture(t)
	for i := 0; i < cap(f.svc.uploadSlots); i++ {
		f.svc.uploadSlots <- struct{}{}
	}
	_, up := f.upload(t, 10)
	if err := f.svc.ReceiveUpload(context.Background(), testProjX, "files", up); !errors.Is(err, ErrUploadBusy) {
		t.Fatalf("got %v, want ErrUploadBusy", err)
	}
	<-f.svc.uploadSlots
	_, up = f.upload(t, 10)
	if err := f.svc.ReceiveUpload(context.Background(), testProjX, "files", up); err != nil {
		t.Fatalf("a free slot must take the upload: %v", err)
	}
	if len(f.svc.uploadSlots) != cap(f.svc.uploadSlots)-1 {
		t.Fatal("a finished upload must give its slot back")
	}
}

func TestReceiveUploadAStoreFailureLeavesNothingAndNamesNothing(t *testing.T) {
	f := newLinkedFixture(t)
	f.blobs.putErr = errors.New(`Put "https://acct123.r2.cloudflarestorage.com/platform/projects/p/buckets/bkt_x/y": dial tcp: refused`)
	out, up := f.upload(t, 10)
	err := f.svc.ReceiveUpload(context.Background(), testProjX, "files", up)
	if err == nil {
		t.Fatal("a failing store must fail the upload")
	}
	if f.blobs.has(testProjX, f.bucket.ID, stagingObjectKey(out.UploadID)) {
		t.Fatal("a failed upload left bytes")
	}
}

func TestSignUploadURLRefusesAFileOverTheSinglePutCap(t *testing.T) {
	f := newLinkedFixture(t)
	_, err := f.svc.SignUploadURL(context.Background(), testProjX, "files", "FREE", UploadURLRequest{Key: "big", MimeType: "video/mp4", Size: MaxOwnHostPutBytes + 1})
	var invalid *ValidationError
	if !errors.As(err, &invalid) || !strings.Contains(invalid.Msg, "in parts") {
		t.Fatalf("got %v, want the validation refusal that points to parts", err)
	}
	if _, err := f.svc.SignUploadURL(context.Background(), testProjX, "files", "FREE", UploadURLRequest{Key: "big", MimeType: "video/mp4", Size: MaxOwnHostPutBytes}); err != nil {
		t.Fatalf("the cap itself must be allowed: %v", err)
	}
}

func (f *linkedFixture) confirmed(t *testing.T, key string, data []byte, mime string) {
	t.Helper()
	out, err := f.svc.SignUploadURL(context.Background(), testProjX, "files", "FREE", UploadURLRequest{Key: key, MimeType: mime, Size: int64(len(data))})
	if err != nil {
		t.Fatal(err)
	}
	f.blobs.putBytes(testProjX, f.bucket.ID, stagingObjectKey(out.UploadID), mime, data)
	if _, err := f.svc.ConfirmUpload(context.Background(), testProjX, "files", "FREE", "u", ConfirmUploadRequest{Key: key, UploadID: out.UploadID}); err != nil {
		t.Fatal(err)
	}
}

func (f *linkedFixture) downloadQuery(t *testing.T, key string) SignedRead {
	t.Helper()
	out, err := f.svc.SignDownloadURL(context.Background(), testProjX, "files", key)
	if err != nil {
		t.Fatal(err)
	}
	q := parseLink(t, out.URL).query
	return SignedRead{Exp: q.Get("exp"), Sig: q.Get("sig"), Download: q.Get("d") == "1"}
}

func TestOpenSignedStreamsTheObjectAndHonoursRange(t *testing.T) {
	f := newLinkedFixture(t)
	f.confirmed(t, "n.txt", []byte("0123456789"), "text/plain")
	link := f.downloadQuery(t, "n.txt")
	obj, err := f.svc.OpenSigned(context.Background(), testProjX, "files", "n.txt", link, ReadRequest{Range: "bytes=3-5"})
	if err != nil {
		t.Fatalf("OpenSigned: %v", err)
	}
	defer obj.Body.Close()
	body, _ := io.ReadAll(obj.Body)
	if string(body) != "345" || !obj.Partial || obj.ContentRange != "bytes 3-5/10" {
		t.Fatalf("range read: %q partial=%v %q", body, obj.Partial, obj.ContentRange)
	}
	head, err := f.svc.OpenSigned(context.Background(), testProjX, "files", "n.txt", link, ReadRequest{HeadOnly: true})
	if err != nil || head.Body != nil || head.ContentLength != 10 {
		t.Fatalf("head: %v %+v", err, head)
	}
}

func TestOpenSignedRefusesEveryBadLinkWithTheSameError(t *testing.T) {
	f := newLinkedFixture(t)
	f.confirmed(t, "n.txt", []byte("0123456789"), "text/plain")
	f.confirmed(t, "o.txt", []byte("other"), "text/plain")
	good := f.downloadQuery(t, "n.txt")
	cases := map[string]struct {
		key  string
		link SignedRead
	}{
		"another key":   {"o.txt", good},
		"bad signature": {"n.txt", SignedRead{Exp: good.Exp, Sig: "AAAA"}},
		"no signature":  {"n.txt", SignedRead{Exp: good.Exp}},
		"download flag": {"n.txt", SignedRead{Exp: good.Exp, Sig: good.Sig, Download: !good.Download}},
		"no such key":   {"ghost.txt", good},
		"traversal":     {"../x", good},
	}
	for name, c := range cases {
		if obj, err := f.svc.OpenSigned(context.Background(), testProjX, "files", c.key, c.link, ReadRequest{}); !errors.Is(err, ErrObjectNotFound) || obj != nil {
			t.Errorf("%s: got %v %v, want ErrObjectNotFound", name, obj, err)
		}
	}
	if _, err := f.svc.OpenSigned(context.Background(), testProjX, "nope", "n.txt", good, ReadRequest{}); !errors.Is(err, ErrObjectNotFound) {
		t.Errorf("unknown bucket: %v", err)
	}
	if _, err := f.svc.OpenSigned(context.Background(), "proj-other", "files", "n.txt", good, ReadRequest{}); !errors.Is(err, ErrObjectNotFound) {
		t.Errorf("another project: %v", err)
	}
	f.svc.links.now = func() time.Time { return f.now.Add(downloadLinkTTL + time.Second) }
	if _, err := f.svc.OpenSigned(context.Background(), testProjX, "files", "n.txt", good, ReadRequest{}); !errors.Is(err, ErrObjectNotFound) {
		t.Errorf("expired: %v", err)
	}
}

func TestOpenSignedFailsOnABucketRecreatedUnderTheSameName(t *testing.T) {
	f := newLinkedFixture(t)
	f.confirmed(t, "n.txt", []byte("0123456789"), "text/plain")
	good := f.downloadQuery(t, "n.txt")
	ctx := context.Background()
	if err := f.svc.DeleteObject(ctx, testProjX, "files", "n.txt"); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.DeleteBucket(ctx, testProjX, "files"); err != nil {
		t.Fatal(err)
	}
	again, err := f.svc.CreateBucket(ctx, testProjX, CreateBucketRequest{Name: "files"})
	if err != nil {
		t.Fatal(err)
	}
	f.blobs.putBytes(testProjX, again.ID, "n.txt", "text/plain", []byte("new bucket"))
	_ = f.svc.store.CreateObject(ctx, &Object{BucketID: again.ID, Key: "n.txt", MimeType: "text/plain"})
	if _, err := f.svc.OpenSigned(ctx, testProjX, "files", "n.txt", good, ReadRequest{}); !errors.Is(err, ErrObjectNotFound) {
		t.Fatalf("a link made for the deleted bucket read the new one: %v", err)
	}
}

func TestPublicBucketLinkNamesNeitherTheStoreNorTheBucketID(t *testing.T) {
	f := newLinkedFixture(t)
	pub, err := f.svc.CreateBucket(context.Background(), testProjX, CreateBucketRequest{Name: "pub", Public: true})
	if err != nil {
		t.Fatal(err)
	}
	out, err := f.svc.SignDownloadURL(context.Background(), testProjX, "pub", "a b.png")
	if err != nil {
		t.Fatal(err)
	}
	if !out.Public || strings.Contains(out.URL, pub.ID) || strings.Contains(out.URL, "?") ||
		!strings.HasSuffix(out.URL, "/storage/v1/object/public/"+testProjX+"/pub/a%20b.png") {
		t.Fatalf("public link: %+v", out)
	}
}

func TestOpenSignedRefusesABucketBeingDeleted(t *testing.T) {
	f := newLinkedFixture(t)
	f.confirmed(t, "n.txt", []byte("0123456789"), "text/plain")
	good := f.downloadQuery(t, "n.txt")
	if err := f.svc.store.SetBucketStatus(context.Background(), testProjX, "files", BucketStatusDeleting); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.OpenSigned(context.Background(), testProjX, "files", "n.txt", good, ReadRequest{}); !errors.Is(err, ErrObjectNotFound) {
		t.Fatalf("a bucket being deleted still served: %v", err)
	}
}
