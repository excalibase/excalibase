package storagesvc

import (
	"context"
	"errors"
	"testing"
	"time"
)

// plainStore is an object store that cannot run multipart uploads.
type plainStore struct{ ObjectStore }

func TestS3Multipart_AStoreWithoutMultipartRefusesEveryCallAndRecordsNothing(t *testing.T) {
	f := newS3WriteFixture(t, CreateBucketRequest{}, nil)
	svc := NewServiceWithObjectStore(newMemStore(), plainStore{f.store}, nil)
	ctx := context.Background()
	if _, err := svc.CreateBucket(ctx, testProjX, CreateBucketRequest{Name: "photos"}); err != nil {
		t.Fatal(err)
	}
	ref := MultipartRef{StagingID: "mpu_1", BackendID: "be"}
	if _, err := svc.S3CreateMultipart(ctx, testProjX, "photos", "FREE", "a.bin", "text/plain"); !errors.Is(err, errNoMultipart) {
		t.Errorf("create: %v", err)
	}
	if err := svc.S3AbortMultipart(ctx, testProjX, "photos", ref); !errors.Is(err, errNoMultipart) {
		t.Errorf("abort: %v", err)
	}
	if _, err := svc.S3ListParts(ctx, testProjX, "photos", ref, 0, 10); !errors.Is(err, errNoMultipart) {
		t.Errorf("list: %v", err)
	}
}

func TestS3Multipart_AbortAndListRefuseAnotherProjectsBucket(t *testing.T) {
	f := newS3WriteFixture(t, CreateBucketRequest{}, nil)
	ctx := context.Background()
	ref, err := f.svc.S3CreateMultipart(ctx, testProjX, "photos", "FREE", "a.bin", "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.svc.S3AbortMultipart(ctx, "other", "photos", *ref); !errors.Is(err, ErrBucketNotFound) {
		t.Errorf("abort: %v", err)
	}
	if _, err := f.svc.S3ListParts(ctx, "other", "photos", *ref, 0, 10); !errors.Is(err, ErrBucketNotFound) {
		t.Errorf("list: %v", err)
	}
	if _, ok := f.store.multipart().opened[ref.BackendID]; !ok {
		t.Error("another project's abort ended the upload")
	}
}

func TestS3ListParts_AnEmptyOrOversizedLimitFallsBackToOnePage(t *testing.T) {
	f := newS3WriteFixture(t, CreateBucketRequest{}, nil)
	ctx := context.Background()
	ref, _ := f.svc.S3CreateMultipart(ctx, testProjX, "photos", "FREE", "a.bin", "text/plain")
	for n := int32(1); n <= partsPage+1; n++ {
		f.store.addPart(ref.BackendID, n, 1)
	}
	for _, limit := range []int32{0, -1, partsPage + 50} {
		page, err := f.svc.S3ListParts(ctx, testProjX, "photos", *ref, 0, limit)
		if err != nil || len(page.Parts) != partsPage || !page.Truncated || page.NextAfter != partsPage {
			t.Errorf("limit %d: %d parts truncated=%v next=%d %v", limit, len(page.Parts), page.Truncated, page.NextAfter, err)
		}
	}
}

func TestPartLedger_SweepDropsExpiredHoldsOfEveryUploadAndKeepsTheLiveOnes(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	var l partLedger
	if err := l.record("p1", "up-a", 1, 10, now.Add(time.Minute), now); err != nil {
		t.Fatal(err)
	}
	if err := l.record("p1", "up-b", 1, 20, now.Add(time.Hour), now); err != nil {
		t.Fatal(err)
	}
	if err := l.record("p2", "up-c", 1, 30, now.Add(time.Minute), now); err != nil {
		t.Fatal(err)
	}
	if l.size() != 3 {
		t.Fatalf("holds = %d", l.size())
	}
	later := now.Add(2 * time.Minute)
	if err := l.record("p1", "up-b", 2, 5, now.Add(time.Hour), later); err != nil {
		t.Fatal(err)
	}
	if l.size() != 2 {
		t.Fatalf("after the sweep holds = %d, want up-b's two", l.size())
	}
	if _, ok := l.links["up-a"]; ok {
		t.Error("an upload left empty stays in the ledger")
	}
	if _, ok := l.owner["up-c"]; ok {
		t.Error("an emptied upload keeps its owner")
	}
	if l.perProject["p1"] != 2 || l.perProject["p2"] != 0 {
		t.Errorf("per project = %v", l.perProject)
	}
	if got := l.held("up-b", nil, 2, later); got != 20 {
		t.Errorf("held besides part 2 = %d, want 20", got)
	}
}
