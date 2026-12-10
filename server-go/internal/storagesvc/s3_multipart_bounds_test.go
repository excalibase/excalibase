package storagesvc

import (
	"context"
	"errors"
	"testing"
	"time"
)

func openUploadCount(f *s3WriteFixture) int {
	m := f.store.multipart()
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.opened)
}

func TestDeleteBucket_AbortsItsOpenMultipartUploadsAndKeepsOthers(t *testing.T) {
	f := newS3WriteFixture(t, CreateBucketRequest{}, map[string]int64{"free": 1000})
	ctx := context.Background()
	if _, err := f.svc.CreateBucket(ctx, testProjX, CreateBucketRequest{Name: "other"}); err != nil {
		t.Fatal(err)
	}
	gone, err := f.svc.S3CreateMultipart(ctx, testProjX, "photos", "FREE", "a.bin", "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	kept, err := f.svc.S3CreateMultipart(ctx, testProjX, "other", "FREE", "b.bin", "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.S3PartLink(ctx, testProjX, "photos", "FREE", *gone, 1, 400); err != nil {
		t.Fatal(err)
	}
	f.store.addPart(gone.BackendID, 1, 400)

	if err := f.svc.DeleteBucket(ctx, testProjX, "photos"); err != nil {
		t.Fatalf("delete bucket: %v", err)
	}
	if got := openUploadCount(f); got != 1 {
		t.Fatalf("%d uploads open after the delete, want only the other bucket's", got)
	}
	// The 400 bytes the deleted bucket's upload held no longer count against the quota.
	if _, err := f.svc.S3PartLink(ctx, testProjX, "other", "FREE", *kept, 1, 900); err != nil {
		t.Fatalf("the deleted bucket's parts still hold the quota: %v", err)
	}
}

func TestReap_AbortsStaleUploadsEvenWhenEveryBucketIsBeingDeleted(t *testing.T) {
	f := newS3WriteFixture(t, CreateBucketRequest{}, nil)
	now := time.Now().UTC()
	f.svc.now = func() time.Time { return now }
	f.store.multipart().clock = func() time.Time { return now }
	ctx := context.Background()
	if _, err := f.svc.S3CreateMultipart(ctx, testProjX, "photos", "FREE", "a.bin", "text/plain"); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.store.SetBucketStatus(ctx, testProjX, "photos", BucketStatusDeleting); err != nil {
		t.Fatal(err)
	}
	later := now.Add(MultipartTTL + DefaultUnconfirmedGrace + time.Minute)
	if _, err := f.svc.ReapUnconfirmedUploads(ctx, DefaultUnconfirmedGrace, later); err != nil {
		t.Fatal(err)
	}
	if got := openUploadCount(f); got != 0 {
		t.Fatalf("%d stale uploads left because their bucket was being deleted", got)
	}
}

func TestPartLedger_EveryWritePrunesExpiredHoldsOfAnyUploadAndTheSizeIsCapped(t *testing.T) {
	var ledger partLedger
	now := time.Now()
	ledger.record("u-old", 1, 10, now.Add(time.Minute), now)
	ledger.record("u-old", 2, 10, now.Add(time.Minute), now)
	later := now.Add(time.Hour)
	ledger.record("u-new", 1, 10, later.Add(time.Minute), later)
	if _, ok := ledger.links["u-old"]; ok {
		t.Fatal("an upload nobody asks about again kept its expired holds")
	}
	ledger.limit = 100
	for number := int32(1); number <= 300; number++ {
		ledger.record("u-big", number, 1, later.Add(time.Duration(number)*time.Second), later)
	}
	if got := ledger.size(); got != 100 {
		t.Fatalf("the ledger holds %d links, the cap is 100", got)
	}
	if _, kept := ledger.links["u-big"][300]; !kept {
		t.Fatal("the newest link was evicted instead of the soonest to expire")
	}
}

func TestS3PartLink_AWaiterWhoseRequestEndedStopsWaitingForTheProjectLock(t *testing.T) {
	f := newS3WriteFixture(t, CreateBucketRequest{}, nil)
	ctx := context.Background()
	ref, err := f.svc.S3CreateMultipart(ctx, testProjX, "photos", "FREE", "a.bin", "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	held, err := f.svc.lockLocal(ctx, multipartLockPrefix+testProjX)
	if err != nil {
		t.Fatal(err)
	}
	defer held()
	waitCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := f.svc.S3PartLink(waitCtx, testProjX, "photos", "FREE", *ref, 1, 10)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("waiter error = %v, want the deadline", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("a waiter whose request ended kept waiting for the lock")
	}
}

func TestS3PartLink_OtherUploadsStoredPartsAreListedOncePerShortWindow(t *testing.T) {
	f := newS3WriteFixture(t, CreateBucketRequest{}, map[string]int64{"free": 100000})
	now := time.Now()
	f.svc.now = func() time.Time { return now }
	ctx := context.Background()
	var refs []*MultipartRef
	for i := 0; i < 5; i++ {
		ref, err := f.svc.S3CreateMultipart(ctx, testProjX, "photos", "FREE", "a.bin", "text/plain")
		if err != nil {
			t.Fatal(err)
		}
		refs = append(refs, ref)
	}
	m := f.store.multipart()
	count := func() int { m.mu.Lock(); defer m.mu.Unlock(); return m.partListings }
	if _, err := f.svc.S3PartLink(ctx, testProjX, "photos", "FREE", *refs[0], 1, 10); err != nil {
		t.Fatal(err)
	}
	before := count()
	for n := int32(2); n <= 6; n++ {
		if _, err := f.svc.S3PartLink(ctx, testProjX, "photos", "FREE", *refs[0], n, 10); err != nil {
			t.Fatal(err)
		}
	}
	// Each further part lists only its own upload; the four others come from the short-lived record.
	if got := count() - before; got != 5 {
		t.Fatalf("%d part listings for 5 more parts, want 5 (one each, the others' cached)", got)
	}
	now = now.Add(storedPartsTTL + time.Second)
	before = count()
	if _, err := f.svc.S3PartLink(ctx, testProjX, "photos", "FREE", *refs[0], 7, 10); err != nil {
		t.Fatal(err)
	}
	if got := count() - before; got != 5 {
		t.Fatalf("%d listings after the window passed, want a fresh 5", got)
	}
}

func TestPurgeProjectObjects_AbortsTheProjectsOpenMultipartUploads(t *testing.T) {
	f := newS3WriteFixture(t, CreateBucketRequest{}, nil)
	ctx := context.Background()
	if _, err := f.svc.S3CreateMultipart(ctx, testProjX, "photos", "FREE", "a.bin", "text/plain"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.PurgeProjectObjects(ctx, testProjX); err != nil {
		t.Fatal(err)
	}
	if got := openUploadCount(f); got != 0 {
		t.Fatalf("%d uploads left open after the project's purge", got)
	}
}
