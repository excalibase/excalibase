package storagesvc

import (
	"context"
	"errors"
	"io"
	"testing"
)

func publicOriginService(t *testing.T) *Service {
	t.Helper()
	store := newMemStore()
	blobs := newFakeObjectStore()
	ctx := context.Background()
	for _, b := range []*Bucket{
		{ID: "pub-id", ProjectID: "proj1", Name: "pub", Public: true, Status: BucketStatusActive},
		{ID: "priv-id", ProjectID: "proj1", Name: "priv", Status: BucketStatusActive},
		{ID: "going-id", ProjectID: "proj1", Name: "going", Public: true, Status: BucketStatusDeleting},
		{ID: "other-id", ProjectID: "proj2", Name: "pub", Public: true, Status: BucketStatusActive},
	} {
		if err := store.CreateBucket(ctx, b); err != nil {
			t.Fatal(err)
		}
		_ = store.CreateObject(ctx, &Object{BucketID: b.ID, Key: "logo.png", MimeType: "image/png"})
		blobs.putBytes(b.ProjectID, b.ID, "logo.png", "image/png", []byte("0123456789"))
	}
	return NewServiceWithObjectStore(store, blobs, nil)
}

func TestThePublicOriginServesAnObjectOfAPublicBucket(t *testing.T) {
	obj, err := publicOriginService(t).OpenPublicOrigin(context.Background(), "proj1", "pub-id", "logo.png", ReadRequest{})
	if err != nil {
		t.Fatalf("a public object is served: %v", err)
	}
	defer obj.Body.Close()
	if body, _ := io.ReadAll(obj.Body); string(body) != "0123456789" {
		t.Fatalf("the bytes come from the store: %q", body)
	}
}

func TestThePublicOriginAnswersNotFoundForEverythingElseTheSameWay(t *testing.T) {
	svc := publicOriginService(t)
	cases := map[string][3]string{
		"private bucket":            {"proj1", "priv-id", "logo.png"},
		"unknown bucket":            {"proj1", "nope", "logo.png"},
		"unknown key":               {"proj1", "pub-id", "ghost.png"},
		"bucket of another project": {"proj1", "other-id", "logo.png"},
		"bucket being deleted":      {"proj1", "going-id", "logo.png"},
		"traversal":                 {"proj1", "pub-id", "../x"},
	}
	for name, c := range cases {
		obj, err := svc.OpenPublicOrigin(context.Background(), c[0], c[1], c[2], ReadRequest{})
		if !errors.Is(err, ErrObjectNotFound) || obj != nil {
			t.Errorf("%s: want ErrObjectNotFound and nothing opened, got %v %v", name, obj, err)
		}
	}
}

// A public read by the bucket's name is the same rule: only a public, active
// bucket's catalogued object opens.
func TestAPublicReadByNameOpensOnlyPublicActiveObjects(t *testing.T) {
	svc := publicOriginService(t)
	ctx := context.Background()
	if obj, err := svc.OpenPublic(ctx, "proj1", "pub", "logo.png", ReadRequest{Range: "bytes=2-4"}); err != nil {
		t.Fatalf("public read: %v", err)
	} else {
		defer obj.Body.Close()
		if body, _ := io.ReadAll(obj.Body); string(body) != "234" || !obj.Partial || obj.ContentRange != "bytes 2-4/10" {
			t.Fatalf("range: %q partial=%v %q", body, obj.Partial, obj.ContentRange)
		}
	}
	for name, c := range map[string][2]string{"private": {"priv", "logo.png"}, "unknown bucket": {"nope", "logo.png"}, "deleting": {"going", "logo.png"}, "no row": {"pub", "ghost.png"}} {
		if _, err := svc.OpenPublic(ctx, "proj1", c[0], c[1], ReadRequest{}); !errors.Is(err, ErrObjectNotFound) {
			t.Errorf("%s: got %v want ErrObjectNotFound", name, err)
		}
	}
}
