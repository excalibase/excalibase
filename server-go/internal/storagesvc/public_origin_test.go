package storagesvc

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func publicOriginService(t *testing.T) *Service {
	t.Helper()
	store := newMemStore()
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
	}
	return newTestService(t, store, nil)
}

func TestThePublicOriginServesAnObjectOfAPublicBucket(t *testing.T) {
	url, err := publicOriginService(t).PublicOriginURL(context.Background(), "proj1", "pub-id", "logo.png")
	if err != nil || !strings.Contains(url, "projects/proj1/buckets/pub-id/logo.png") {
		t.Fatalf("a public object is served: %q %v", url, err)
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
		url, err := svc.PublicOriginURL(context.Background(), c[0], c[1], c[2])
		if !errors.Is(err, ErrObjectNotFound) || url != "" {
			t.Errorf("%s: want ErrObjectNotFound and no URL, got %q %v", name, url, err)
		}
	}
}
