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
	ledger.record("p", "u-old", 1, 10, now.Add(time.Minute), now)
	ledger.record("p", "u-old", 2, 10, now.Add(time.Minute), now)
	later := now.Add(time.Hour)
	ledger.record("p", "u-new", 1, 10, later.Add(time.Minute), later)
	if _, ok := ledger.links["u-old"]; ok {
		t.Fatal("an upload nobody asks about again kept its expired holds")
	}
}

// A project at its cap is refused new holds; nothing is evicted, so one
// project filling its share cannot drop another's holds or its own.
func TestPartLedger_AProjectAtItsCapIsRefusedAndNobodysHoldsAreEvicted(t *testing.T) {
	var ledger partLedger
	ledger.limit = 100
	now := time.Now()
	if err := ledger.record("b", "u-b", 1, 5, now.Add(time.Second), now); err != nil {
		t.Fatal(err)
	}
	if err := ledger.record("a", "u-a", 1, 5, now.Add(time.Minute), now); err != nil {
		t.Fatal(err)
	}
	var refused int
	for number := int32(2); number <= 300; number++ {
		err := ledger.record("a", "u-flood", number, 1, now.Add(time.Hour), now)
		if errors.Is(err, ErrTooManyPartLinks) {
			refused++
		} else if err != nil {
			t.Fatal(err)
		}
	}
	if refused == 0 {
		t.Fatal("a project past its cap was never refused")
	}
	if _, ok := ledger.links["u-a"][1]; !ok {
		t.Fatal("the project's own earlier hold was evicted by its flood")
	}
	if _, ok := ledger.links["u-b"][1]; !ok {
		t.Fatal("another project's hold was evicted")
	}
	if err := ledger.record("b", "u-b", 2, 5, now.Add(time.Minute), now); err != nil {
		t.Fatalf("a project under its cap was refused because another was full: %v", err)
	}
	if err := ledger.record("a", "u-a", 1, 9, now.Add(time.Minute), now); err != nil {
		t.Fatalf("a part link asked for again replaces its hold even at the cap: %v", err)
	}
	ledger.forget("u-flood")
	if err := ledger.record("a", "u-a", 2, 5, now.Add(time.Minute), now); err != nil {
		t.Fatalf("a project whose upload ended must have room again: %v", err)
	}
}

// A flood of links for one upload cannot push the per-upload size cap aside:
// the earlier part's hold stays, so the next big part is still refused.
func TestS3PartLink_AFloodOnOneUploadDoesNotLetAnotherGetPastItsCap(t *testing.T) {
	f := newS3WriteFixture(t, CreateBucketRequest{FileSizeLimit: 1000}, map[string]int64{"free": 1 << 20})
	f.svc.parts.limit = 5
	ctx := context.Background()
	first, err := f.svc.S3CreateMultipart(ctx, testProjX, "photos", "FREE", "a.bin", "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	flood, err := f.svc.S3CreateMultipart(ctx, testProjX, "photos", "FREE", "b.bin", "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.S3PartLink(ctx, testProjX, "photos", "FREE", *first, 1, 600); err != nil {
		t.Fatal(err)
	}
	var refused bool
	for number := int32(1); number <= 20; number++ {
		if _, err := f.svc.S3PartLink(ctx, testProjX, "photos", "FREE", *flood, number, 1); errors.Is(err, ErrTooManyPartLinks) {
			refused = true
		}
	}
	if !refused {
		t.Fatal("the flood was never refused")
	}
	if _, err := f.svc.S3PartLink(ctx, testProjX, "photos", "FREE", *first, 2, 600); !errors.Is(err, ErrEntityTooLarge) {
		t.Fatalf("part 2 got %v, want the per-upload cap to refuse it", err)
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

// A bucket delete takes the project's cross-process multipart lock, so an
// upload another replica is starting is either seen by the delete or sees the
// bucket as deleting; none is granted in between and left behind.
func TestDeleteBucket_EndsItsUploadsUnderTheStoresCrossProcessLock(t *testing.T) {
	store := &lockingStore{memStore: newMemStore()}
	svc := NewServiceWithObjectStore(store, newFakeObjectStore(), nil)
	ctx := context.Background()
	if _, err := svc.CreateBucket(ctx, testProjX, CreateBucketRequest{Name: "photos"}); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteBucket(ctx, testProjX, "photos"); err != nil {
		t.Fatal(err)
	}
	for _, key := range store.held {
		if key == multipartLockPrefix+testProjX {
			return
		}
	}
	t.Fatalf("locks taken from the store: %v, want the project's multipart lock", store.held)
}

// An upload left behind by a bucket that is deleting or gone is ended by the
// next sweep whatever its age, in a project that still has other buckets.
func TestReap_AbortsFreshUploadsOfBucketsThatAreDeletingOrGone(t *testing.T) {
	f := newS3WriteFixture(t, CreateBucketRequest{}, nil)
	ctx := context.Background()
	now := time.Now().UTC()
	f.svc.now = func() time.Time { return now }
	f.store.multipart().clock = func() time.Time { return now }
	if _, err := f.svc.CreateBucket(ctx, testProjX, CreateBucketRequest{Name: "live"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.S3CreateMultipart(ctx, testProjX, "photos", "FREE", "a.bin", "text/plain"); err != nil {
		t.Fatal(err)
	}
	liveRef, err := f.svc.S3CreateMultipart(ctx, testProjX, "live", "FREE", "b.bin", "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.CreateMultipartUpload(ctx, testProjX, "bkt-gone", stagingObjectKey("mpu_gone"), "text/plain"); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.store.SetBucketStatus(ctx, testProjX, "photos", BucketStatusDeleting); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.ReapUnconfirmedUploads(ctx, DefaultUnconfirmedGrace, now); err != nil {
		t.Fatal(err)
	}
	if got := openUploadCount(f); got != 1 {
		t.Fatalf("%d uploads open after the sweep, want only the live bucket's", got)
	}
	if err := f.svc.S3AbortMultipart(ctx, testProjX, "live", *liveRef); err != nil {
		t.Fatalf("the live bucket's upload was ended: %v", err)
	}
}

// afterListStore runs hook once, right after the first ListAllBuckets returns, the way a request on another
// replica lands in the middle of a sweep.
type afterListStore struct {
	*memStore
	hook func()
}

func (s *afterListStore) ListAllBuckets(ctx context.Context) ([]Bucket, error) {
	buckets, err := s.memStore.ListAllBuckets(ctx)
	if hook := s.hook; hook != nil {
		s.hook = nil
		hook()
	}
	return buckets, err
}

// A bucket made, with an upload in it, after the sweep listed the buckets is live: the sweep keeps its upload.
func TestReap_KeepsUploadsOfBucketsCreatedAfterTheSweepListedBuckets(t *testing.T) {
	store := &afterListStore{memStore: newMemStore()}
	blobs := newFakeObjectStore()
	svc := NewServiceWithObjectStore(store, blobs, nil)
	ctx := context.Background()
	now := time.Now().UTC()
	svc.now = func() time.Time { return now }
	blobs.multipart().clock = func() time.Time { return now }
	if _, err := svc.CreateBucket(ctx, testProjX, CreateBucketRequest{Name: "early"}); err != nil {
		t.Fatal(err)
	}
	var lateRef *MultipartRef
	store.hook = func() {
		if _, err := svc.CreateBucket(ctx, testProjX, CreateBucketRequest{Name: "late"}); err != nil {
			t.Error(err)
			return
		}
		ref, err := svc.S3CreateMultipart(ctx, testProjX, "late", "FREE", "c.bin", "text/plain")
		if err != nil {
			t.Error(err)
			return
		}
		lateRef = ref
	}
	if _, err := svc.ReapUnconfirmedUploads(ctx, DefaultUnconfirmedGrace, now); err != nil {
		t.Fatal(err)
	}
	if lateRef == nil {
		t.Fatal("the hook did not run")
	}
	m := blobs.multipart()
	m.mu.Lock()
	got := len(m.opened)
	m.mu.Unlock()
	if got != 1 {
		t.Fatalf("%d uploads open after the sweep, want the late bucket's one", got)
	}
}
