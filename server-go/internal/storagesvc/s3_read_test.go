package storagesvc

import (
	"context"
	"errors"
	"sort"
	"strings"
	"testing"
	"time"
)

// orderedStore lists the way the SQL store does: by key, after a cursor, one
// page at a time with the last key of a full page as the next cursor.
type orderedStore struct{ *memStore }

func (o orderedStore) ListObjects(_ context.Context, bucketID, prefix string, limit int, cursor string) ([]Object, string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	var all []Object
	for _, obj := range o.objects[bucketID] {
		if strings.HasPrefix(obj.Key, prefix) && obj.Key > cursor {
			all = append(all, *obj)
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Key < all[j].Key })
	if len(all) > limit {
		return all[:limit], all[limit-1].Key, nil
	}
	return all, "", nil
}

type s3Fixture struct {
	svc    *Service
	store  orderedStore
	bucket *Bucket
}

func newS3Fixture(t *testing.T, keys ...string) *s3Fixture {
	t.Helper()
	store := orderedStore{newMemStore()}
	svc := NewServiceWithObjectStore(store, newFakeObjectStore(), nil)
	bucket, err := svc.CreateBucket(context.Background(), testProjX, CreateBucketRequest{Name: "photos"})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range keys {
		row := &Object{ID: "obj-" + key, BucketID: bucket.ID, Key: key, Size: 3, MimeType: "text/plain", ETag: `"e-` + key + `"`, UpdatedAt: time.Unix(1700000000, 0).UTC()}
		if err := store.CreateObject(context.Background(), row); err != nil {
			t.Fatal(err)
		}
	}
	return &s3Fixture{svc: svc, store: store, bucket: bucket}
}

func (f *s3Fixture) page(t *testing.T, req S3ListRequest) *S3ListResult {
	t.Helper()
	got, err := f.svc.S3List(context.Background(), testProjX, "photos", req)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func keysOf(objects []S3Object) []string {
	out := []string{}
	for _, o := range objects {
		out = append(out, o.Key)
	}
	return out
}

func TestS3List_PagesThroughEveryKeyOnceInOrder(t *testing.T) {
	f := newS3Fixture(t, "a", "b", "c", "d", "e")
	var seen []string
	req := S3ListRequest{MaxKeys: 2}
	for pages := 0; ; pages++ {
		got := f.page(t, req)
		seen = append(seen, keysOf(got.Objects)...)
		if !got.Truncated {
			break
		}
		if pages > 5 || got.NextToken == "" {
			t.Fatalf("paging does not end: %+v", got)
		}
		req.Token = got.NextToken
	}
	if strings.Join(seen, ",") != "a,b,c,d,e" {
		t.Fatalf("seen = %v", seen)
	}
}

func TestS3List_DelimiterRollsUpPrefixesAndNeverRepeatsOneAcrossPages(t *testing.T) {
	f := newS3Fixture(t, "a/1", "a/2", "a/3", "b", "c/x", "c/y", "d")
	req := S3ListRequest{Delimiter: "/", MaxKeys: 2}
	var objects, prefixes []string
	for pages := 0; pages < 6; pages++ {
		got := f.page(t, req)
		objects = append(objects, keysOf(got.Objects)...)
		prefixes = append(prefixes, got.CommonPrefixes...)
		if len(got.Objects)+len(got.CommonPrefixes) > 2 {
			t.Fatalf("a page holds more than max-keys: %+v", got)
		}
		if !got.Truncated {
			break
		}
		req.Token = got.NextToken
	}
	if strings.Join(objects, ",") != "b,d" || strings.Join(prefixes, ",") != "a/,c/" {
		t.Fatalf("objects %v prefixes %v", objects, prefixes)
	}
}

func TestS3List_PrefixNarrowsAndStaysInsideTheBucket(t *testing.T) {
	f := newS3Fixture(t, "docs/a", "docs/sub/b", "other")
	got := f.page(t, S3ListRequest{Prefix: "docs/", Delimiter: "/", MaxKeys: 10})
	if strings.Join(keysOf(got.Objects), ",") != "docs/a" || strings.Join(got.CommonPrefixes, ",") != "docs/sub/" {
		t.Fatalf("got %+v", got)
	}
}

func TestS3List_ABucketOfAnotherProjectIsNotFoundAndAForgedTokenIsInvalid(t *testing.T) {
	f := newS3Fixture(t, "a")
	if _, err := f.svc.S3List(context.Background(), "proj-other", "photos", S3ListRequest{MaxKeys: 1}); !errors.Is(err, ErrBucketNotFound) {
		t.Fatalf("other project: %v", err)
	}
	var invalid *ValidationError
	if _, err := f.svc.S3List(context.Background(), testProjX, "photos", S3ListRequest{Token: "!!not-base64!!"}); !errors.As(err, &invalid) {
		t.Fatalf("forged token: %v", err)
	}
}

func TestS3Stat_AnswersFromTheCatalogueOnly(t *testing.T) {
	f := newS3Fixture(t, "a.txt")
	obj, err := f.svc.S3Stat(context.Background(), testProjX, "photos", "a.txt")
	if err != nil || obj.Size != 3 {
		t.Fatalf("%v %v", obj, err)
	}
	f.svc.objects.(*fakeObjectStore).put(testProjX, f.bucket.ID, "orphan.txt", 5, "text/plain")
	for _, key := range []string{"orphan.txt", "../a.txt", "a/../a.txt", ".staging/upl_1", "missing"} {
		if _, err := f.svc.S3Stat(context.Background(), testProjX, "photos", key); !errors.Is(err, ErrObjectNotFound) {
			t.Errorf("%q: err = %v, want ErrObjectNotFound", key, err)
		}
	}
	if _, err := f.svc.S3Stat(context.Background(), "proj-other", "photos", "a.txt"); !errors.Is(err, ErrBucketNotFound) {
		t.Errorf("other project: %v", err)
	}
}
