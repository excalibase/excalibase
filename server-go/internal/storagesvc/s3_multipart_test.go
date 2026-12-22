package storagesvc

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeMultipart is the store's multipart state; Complete lands the joined size
// on the staging key, as a real store does.
type fakeMultipart struct {
	mu      sync.Mutex
	parts   map[string]map[int32]int64
	opened  map[string]OpenUpload
	counter int
	// partListings counts the part listings the service asked the store for.
	partListings int
	// joinedAt, when set, dates a joined object as AWS S3 does: from the start of the upload.
	joinedAt time.Time
	clock    func() time.Time
}

// startedAt dates a new upload: the test clock when one is set, otherwise now.
func (m *fakeMultipart) startedAt() time.Time {
	if m.clock != nil {
		return m.clock()
	}
	return time.Now()
}

var multipartStores sync.Map

func (f *fakeObjectStore) multipart() *fakeMultipart {
	state, _ := multipartStores.LoadOrStore(f, &fakeMultipart{parts: map[string]map[int32]int64{}, opened: map[string]OpenUpload{}})
	return state.(*fakeMultipart)
}

func (f *fakeObjectStore) CreateMultipartUpload(_ context.Context, projectID, bucketID, key, _ string) (string, error) {
	m := f.multipart()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.counter++
	id := "backend-" + string(rune('a'+m.counter))
	m.parts[id] = map[int32]int64{}
	m.opened[id] = OpenUpload{ProjectID: projectID, BucketID: bucketID, Key: key, UploadID: id, Initiated: m.startedAt()}
	return id, nil
}

func (f *fakeObjectStore) InternalSignedPartURL(_ context.Context, _, _ string, part PartLink, _ time.Duration) (string, error) {
	return "http://internal/" + part.Key + "/" + part.UploadID, nil
}

// addPart is the store taking a part the link was issued for.
func (f *fakeObjectStore) addPart(uploadID string, number int32, size int64) {
	m := f.multipart()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.parts[uploadID][number] = size
}

func (f *fakeObjectStore) CompleteMultipartUpload(_ context.Context, projectID, bucketID, key, uploadID string, parts []MultipartPart) error {
	m := f.multipart()
	m.mu.Lock()
	defer m.mu.Unlock()
	held, ok := m.parts[uploadID]
	if !ok {
		return ErrNoSuchUpload
	}
	var total int64
	for _, p := range parts {
		size, ok := held[p.Number]
		if !ok {
			return invalidf("part %d is missing", p.Number)
		}
		total += size
	}
	delete(m.parts, uploadID)
	delete(m.opened, uploadID)
	written := time.Now().UTC()
	if !m.joinedAt.IsZero() {
		written = m.joinedAt
	}
	f.putAt(projectID, bucketID, key, total, "text/plain", written)
	return nil
}

func (f *fakeObjectStore) AbortMultipartUpload(_ context.Context, _, _, _, uploadID string) error {
	m := f.multipart()
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.parts[uploadID]; !ok {
		return ErrNoSuchUpload
	}
	delete(m.parts, uploadID)
	delete(m.opened, uploadID)
	return nil
}

func (f *fakeObjectStore) ListOpenMultipartUploads(_ context.Context, projectID string, window UploadWindow, limit int) ([]OpenUpload, error) {
	m := f.multipart()
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []OpenUpload
	for _, open := range m.opened {
		if open.ProjectID == projectID && len(out) < limit && window.holds(open.Initiated) {
			out = append(out, open)
		}
	}
	return out, nil
}

func (f *fakeObjectStore) ListMultipartParts(_ context.Context, _, _, _, uploadID string, after, limit int32) ([]MultipartPart, bool, error) {
	m := f.multipart()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.partListings++
	held, ok := m.parts[uploadID]
	if !ok {
		return nil, false, ErrNoSuchUpload
	}
	numbers := []int{}
	for n := range held {
		if n > after {
			numbers = append(numbers, int(n))
		}
	}
	sort.Ints(numbers)
	var out []MultipartPart
	for _, n := range numbers {
		if len(out) >= int(limit) {
			return out, true, nil
		}
		out = append(out, MultipartPart{Number: int32(n), ETag: "e", Size: held[int32(n)]})
	}
	return out, false, nil
}

func TestS3CreateMultipart_AppliesTheBucketsTypeRulesAndOpensNothingWhenRefused(t *testing.T) {
	f := newS3WriteFixture(t, CreateBucketRequest{AllowedMimeTypes: []string{"image/png"}}, nil)
	ctx := context.Background()
	if _, err := f.svc.S3CreateMultipart(ctx, testProjX, "photos", "FREE", "a.txt", "text/plain"); err == nil {
		t.Fatal("a type the bucket does not take started an upload")
	}
	if _, err := f.svc.S3CreateMultipart(ctx, testProjX, "photos", "FREE", ".staging/x", "image/png"); err == nil {
		t.Fatal("a staging key started an upload")
	}
	if _, err := f.svc.S3CreateMultipart(ctx, "other", "photos", "FREE", "a.png", "image/png"); !errors.Is(err, ErrBucketNotFound) {
		t.Fatalf("another project's bucket: %v", err)
	}
	if f.store.multipart().counter != 0 {
		t.Fatal("a refused create reached the store")
	}
}

func TestS3PartLink_CountsWhatTheUploadHoldsAndLetsAPartNumberBeReplaced(t *testing.T) {
	f := newS3WriteFixture(t, CreateBucketRequest{FileSizeLimit: 100}, nil)
	ctx := context.Background()
	ref, err := f.svc.S3CreateMultipart(ctx, testProjX, "photos", "FREE", "a.bin", "application/octet-stream")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.S3PartLink(ctx, testProjX, "photos", "FREE", *ref, 1, 60); err != nil {
		t.Fatal(err)
	}
	f.store.addPart(ref.BackendID, 1, 60)
	if _, err := f.svc.S3PartLink(ctx, testProjX, "photos", "FREE", *ref, 2, 41); !errors.Is(err, ErrEntityTooLarge) {
		t.Fatalf("a second part past the cap: %v", err)
	}
	if _, err := f.svc.S3PartLink(ctx, testProjX, "photos", "FREE", *ref, 2, 40); err != nil {
		t.Fatalf("a second part at the cap: %v", err)
	}
	if _, err := f.svc.S3PartLink(ctx, testProjX, "photos", "FREE", *ref, 1, 60); err != nil {
		t.Fatalf("replacing part 1 is counted by what it replaces: %v", err)
	}
	for _, bad := range []int32{0, MaxMultipartParts + 1} {
		var invalid *ValidationError
		if _, err := f.svc.S3PartLink(ctx, testProjX, "photos", "FREE", *ref, bad, 1); !errors.As(err, &invalid) {
			t.Errorf("part %d: %v", bad, err)
		}
	}
}

func TestS3CompleteMultipart_RecordsThroughTheConfirmPathAndChargesTheQuota(t *testing.T) {
	f := newS3WriteFixture(t, CreateBucketRequest{}, map[string]int64{"free": 100})
	ctx := context.Background()
	ref, _ := f.svc.S3CreateMultipart(ctx, testProjX, "photos", "FREE", "joined.txt", "text/plain")
	f.store.addPart(ref.BackendID, 1, 40)
	f.store.addPart(ref.BackendID, 2, 30)
	accepted, err := f.svc.S3CompleteMultipart(ctx, testProjX, "photos", "FREE", "s3key:k", S3Completion{Key: "joined.txt", Ref: *ref, Parts: []S3Part{{1, "e"}, {2, "e"}}})
	if err != nil || accepted.Size != 70 {
		t.Fatalf("complete = %+v, %v", accepted, err)
	}
	if _, err := f.svc.S3Stat(ctx, testProjX, "photos", "joined.txt"); err != nil {
		t.Fatalf("not recorded: %v", err)
	}
	over, _ := f.svc.S3CreateMultipart(ctx, testProjX, "photos", "FREE", "over.txt", "text/plain")
	f.store.addPart(over.BackendID, 1, 40)
	if _, err := f.svc.S3CompleteMultipart(ctx, testProjX, "photos", "FREE", "s3key:k", S3Completion{Key: "over.txt", Ref: *over, Parts: []S3Part{{1, "e"}}}); err == nil {
		t.Fatal("an object past the project's quota was recorded")
	}
	if _, err := f.svc.S3Stat(ctx, testProjX, "photos", "over.txt"); err == nil {
		t.Fatal("a refused completion left a row")
	}
	if _, err := f.svc.S3CompleteMultipart(ctx, testProjX, "photos", "FREE", "o", S3Completion{Key: "x", Ref: *ref}); err == nil {
		t.Fatal("a completion with no parts was accepted")
	}
}

func TestS3AbortAndListParts(t *testing.T) {
	f := newS3WriteFixture(t, CreateBucketRequest{}, nil)
	ctx := context.Background()
	ref, _ := f.svc.S3CreateMultipart(ctx, testProjX, "photos", "FREE", "a.bin", "text/plain")
	for n := int32(1); n <= 3; n++ {
		f.store.addPart(ref.BackendID, n, int64(n))
	}
	page, err := f.svc.S3ListParts(ctx, testProjX, "photos", *ref, 0, 2)
	if err != nil || len(page.Parts) != 2 || !page.Truncated || page.NextAfter != 2 {
		t.Fatalf("page = %+v, %v", page, err)
	}
	if err := f.svc.S3AbortMultipart(ctx, testProjX, "photos", *ref); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.S3ListParts(ctx, testProjX, "photos", *ref, 0, 10); !errors.Is(err, ErrNoSuchUpload) {
		t.Fatalf("listing an aborted upload: %v", err)
	}
}

func TestS3CompleteMultipart_AcceptsAJoinedObjectThatTheStoreDatesFromTheStartOfTheUpload(t *testing.T) {
	f := newS3WriteFixture(t, CreateBucketRequest{}, nil)
	ctx := context.Background()
	ref, _ := f.svc.S3CreateMultipart(ctx, testProjX, "photos", "FREE", "slow.bin", "text/plain")
	f.store.addPart(ref.BackendID, 1, 10)
	f.store.multipart().joinedAt = time.Now().Add(-70 * time.Minute)
	if _, err := f.svc.S3CompleteMultipart(ctx, testProjX, "photos", "FREE", "s3key:k", S3Completion{Key: "slow.bin", Ref: *ref, Parts: []S3Part{{1, "e"}}}); err != nil {
		t.Fatalf("an upload that took over an hour: %v", err)
	}
}

func TestS3CompleteMultipart_ARetryAfterAJoinThatWasNotConfirmedFinishesTheConfirm(t *testing.T) {
	f := newS3WriteFixture(t, CreateBucketRequest{}, nil)
	ctx := context.Background()
	ref, _ := f.svc.S3CreateMultipart(ctx, testProjX, "photos", "FREE", "again.bin", "text/plain")
	f.store.addPart(ref.BackendID, 1, 10)
	if err := f.store.CompleteMultipartUpload(ctx, testProjX, f.bucket.ID, stagingObjectKey(ref.StagingID), ref.BackendID, []MultipartPart{{Number: 1}}); err != nil {
		t.Fatal(err)
	}
	done := S3Completion{Key: "again.bin", Ref: *ref, Parts: []S3Part{{1, "e"}}}
	if _, err := f.svc.S3CompleteMultipart(ctx, testProjX, "photos", "FREE", "s3key:k", done); err != nil {
		t.Fatalf("the retry of a join the store already made: %v", err)
	}
	if _, err := f.svc.S3CompleteMultipart(ctx, testProjX, "photos", "FREE", "s3key:k", done); !errors.Is(err, ErrNoSuchUpload) && !errors.Is(err, ErrObjectNotFound) {
		t.Fatalf("a completion with nothing joined and nothing staged: %v", err)
	}
}

func TestS3Multipart_OpenUploadsCountAgainstTheProjectQuotaAndAreLimited(t *testing.T) {
	f := newS3WriteFixture(t, CreateBucketRequest{}, map[string]int64{"free": 100})
	ctx := context.Background()
	first, _ := f.svc.S3CreateMultipart(ctx, testProjX, "photos", "FREE", "a.bin", "text/plain")
	f.store.addPart(first.BackendID, 1, 60)
	second, err := f.svc.S3CreateMultipart(ctx, testProjX, "photos", "FREE", "b.bin", "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.S3PartLink(ctx, testProjX, "photos", "FREE", *second, 1, 41); err == nil {
		t.Fatal("a part that, with another open upload's bytes, goes past the quota was linked")
	}
	if _, err := f.svc.S3PartLink(ctx, testProjX, "photos", "FREE", *second, 1, 40); err != nil {
		t.Fatalf("a part within what is left: %v", err)
	}
	f.store.addPart(second.BackendID, 1, 40)
	if _, err := f.svc.S3CreateMultipart(ctx, testProjX, "photos", "FREE", "c.bin", "text/plain"); err == nil {
		t.Fatal("an upload was started on a project whose open uploads already fill its quota")
	}
}

func TestS3CreateMultipart_RefusesAnotherOpenUploadAtTheLimit(t *testing.T) {
	f := newS3WriteFixture(t, CreateBucketRequest{}, nil)
	ctx := context.Background()
	for i := 0; i < MaxOpenUploads; i++ {
		if _, err := f.svc.S3CreateMultipart(ctx, testProjX, "photos", "FREE", "a.bin", "text/plain"); err != nil {
			t.Fatalf("upload %d: %v", i, err)
		}
	}
	if _, err := f.svc.S3CreateMultipart(ctx, testProjX, "photos", "FREE", "a.bin", "text/plain"); err == nil {
		t.Fatal("an upload past the open-upload limit was started")
	}
}

func TestS3PartLink_PartsStillInFlightCountTowardTheCapUntilTheirLinksExpire(t *testing.T) {
	f := newS3WriteFixture(t, CreateBucketRequest{FileSizeLimit: 100}, nil)
	now := time.Now()
	f.svc.now = func() time.Time { return now }
	ctx := context.Background()
	ref, _ := f.svc.S3CreateMultipart(ctx, testProjX, "photos", "FREE", "p.bin", "text/plain")
	if _, err := f.svc.S3PartLink(ctx, testProjX, "photos", "FREE", *ref, 1, 60); err != nil {
		t.Fatal(err)
	}
	// Part 1 has a link but nothing is stored yet: a parallel part 2 must still see its 60 bytes.
	if _, err := f.svc.S3PartLink(ctx, testProjX, "photos", "FREE", *ref, 2, 41); !errors.Is(err, ErrEntityTooLarge) {
		t.Fatalf("a part that, with a part still uploading, passes the cap: %v", err)
	}
	if _, err := f.svc.S3PartLink(ctx, testProjX, "photos", "FREE", *ref, 2, 40); err != nil {
		t.Fatalf("a part that fits beside the one in flight: %v", err)
	}
	if _, err := f.svc.S3PartLink(ctx, testProjX, "photos", "FREE", *ref, 1, 100); err == nil {
		t.Fatal("a new link for part 1 ignored the 40 bytes of part 2 in flight")
	}
	// A part may run for as long as the gateway lets one put run, long after its link was last
	// accepted: it still counts then.
	now = now.Add(uploadURLTTL + time.Second)
	if _, err := f.svc.S3PartLink(ctx, testProjX, "photos", "FREE", *ref, 3, 100); !errors.Is(err, ErrEntityTooLarge) {
		t.Fatalf("parts still uploading dropped out of the count when their links expired: %v", err)
	}
	now = now.Add(PartInFlightLimit)
	if _, err := f.svc.S3PartLink(ctx, testProjX, "photos", "FREE", *ref, 3, 100); err != nil {
		t.Fatalf("links past the longest a part can run still count: %v", err)
	}
}

func TestS3PartLink_ParallelPartsOfOneUploadNeverGoPastTheCap(t *testing.T) {
	f := newS3WriteFixture(t, CreateBucketRequest{FileSizeLimit: 100}, nil)
	ctx := context.Background()
	ref, _ := f.svc.S3CreateMultipart(ctx, testProjX, "photos", "FREE", "p.bin", "text/plain")
	var granted int32
	var wg sync.WaitGroup
	var mu sync.Mutex
	for n := int32(1); n <= 20; n++ {
		wg.Add(1)
		go func(number int32) {
			defer wg.Done()
			if _, err := f.svc.S3PartLink(ctx, testProjX, "photos", "FREE", *ref, number, 30); err == nil {
				mu.Lock()
				granted++
				mu.Unlock()
			}
		}(n)
	}
	wg.Wait()
	if granted != 3 {
		t.Fatalf("%d parallel links of 30 bytes were granted under a cap of 100, want 3", granted)
	}
}

func TestS3PartLink_ParallelUploadsShareTheProjectQuota(t *testing.T) {
	f := newS3WriteFixture(t, CreateBucketRequest{}, map[string]int64{"free": 100})
	ctx := context.Background()
	var refs []*MultipartRef
	for i := 0; i < 8; i++ {
		ref, err := f.svc.S3CreateMultipart(ctx, testProjX, "photos", "FREE", "p.bin", "text/plain")
		if err != nil {
			t.Fatal(err)
		}
		refs = append(refs, ref)
	}
	var granted int32
	var wg sync.WaitGroup
	var mu sync.Mutex
	for _, ref := range refs {
		wg.Add(1)
		go func(ref *MultipartRef) {
			defer wg.Done()
			if _, err := f.svc.S3PartLink(ctx, testProjX, "photos", "FREE", *ref, 1, 30); err == nil {
				mu.Lock()
				granted++
				mu.Unlock()
			}
		}(ref)
	}
	wg.Wait()
	if granted != 3 {
		t.Fatalf("%d links of 30 bytes granted across uploads under a quota of 100, want 3", granted)
	}
}

func TestS3CreateMultipart_ParallelStartsNeverPassTheOpenUploadLimit(t *testing.T) {
	f := newS3WriteFixture(t, CreateBucketRequest{}, nil)
	ctx := context.Background()
	var started int32
	var wg sync.WaitGroup
	var mu sync.Mutex
	for i := 0; i < 3*MaxOpenUploads; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := f.svc.S3CreateMultipart(ctx, testProjX, "photos", "FREE", "a.bin", "text/plain"); err == nil {
				mu.Lock()
				started++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if started != MaxOpenUploads {
		t.Fatalf("%d uploads started in parallel, the limit is %d", started, MaxOpenUploads)
	}
}

func TestS3CreateMultipart_StagesUnderAnIdThatTheReaperKnowsIsAMultipartOne(t *testing.T) {
	f := newS3WriteFixture(t, CreateBucketRequest{}, nil)
	ref, err := f.svc.S3CreateMultipart(context.Background(), testProjX, "photos", "FREE", "a.bin", "text/plain")
	if err != nil || !strings.HasPrefix(ref.StagingID, multipartStagingPrefix+"_") {
		t.Fatalf("staging id %v, err %v", ref, err)
	}
}

func TestS3CreateMultipart_UploadsPastTheirDayStopCountingAndTheReaperAbortsThem(t *testing.T) {
	f := newS3WriteFixture(t, CreateBucketRequest{}, nil)
	now := time.Now().UTC()
	f.svc.now = func() time.Time { return now }
	f.store.multipart().clock = func() time.Time { return now }
	ctx := context.Background()
	var abandoned []*MultipartRef
	for i := 0; i < MaxOpenUploads; i++ {
		ref, err := f.svc.S3CreateMultipart(ctx, testProjX, "photos", "FREE", "a.bin", "text/plain")
		if err != nil {
			t.Fatalf("upload %d: %v", i, err)
		}
		abandoned = append(abandoned, ref)
	}
	now = now.Add(MultipartTTL + DefaultUnconfirmedGrace + time.Minute)
	if _, err := f.svc.S3CreateMultipart(ctx, testProjX, "photos", "FREE", "a.bin", "text/plain"); err != nil {
		t.Fatalf("uploads nobody can end any more still hold the limit: %v", err)
	}
	if _, err := f.svc.ReapUnconfirmedUploads(ctx, DefaultUnconfirmedGrace, now); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.S3AbortMultipart(ctx, testProjX, "photos", *abandoned[0]); !errors.Is(err, ErrNoSuchUpload) {
		t.Fatalf("an upload past its day and the grace was left open: %v", err)
	}
	f.store.multipart().mu.Lock()
	left := len(f.store.multipart().opened)
	f.store.multipart().mu.Unlock()
	if left != 1 {
		t.Fatalf("%d uploads left open after the sweep, want only the fresh one", left)
	}
}

// lockingStore records the locks a service takes from a store that can lock across processes.
type lockingStore struct {
	*memStore
	mu   sync.Mutex
	held []string
}

func (l *lockingStore) LockProject(_ context.Context, key string) (func(), error) {
	l.mu.Lock()
	l.held = append(l.held, key)
	l.mu.Unlock()
	return func() {}, nil
}

func TestS3Multipart_StartAndPartChecksRunUnderTheStoresCrossProcessLock(t *testing.T) {
	store := &lockingStore{memStore: newMemStore()}
	svc := NewServiceWithObjectStore(store, newFakeObjectStore(), nil)
	ctx := context.Background()
	if _, err := svc.CreateBucket(ctx, testProjX, CreateBucketRequest{Name: "photos"}); err != nil {
		t.Fatal(err)
	}
	ref, err := svc.S3CreateMultipart(ctx, testProjX, "photos", "FREE", "a.bin", "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.S3PartLink(ctx, testProjX, "photos", "FREE", *ref, 1, 10); err != nil {
		t.Fatal(err)
	}
	// Only the start needs the cross-process lock (the open-upload limit); a part check holds the
	// in-process one, because the ledger it guards is per process.
	want := multipartLockPrefix + testProjX
	if len(store.held) != 1 || store.held[0] != want {
		t.Fatalf("locks taken from the store: %v, want %q once", store.held, want)
	}
}

// The metadata a client gave when it started the upload is recorded with the joined object, and a completion
// that carries none leaves the object with none (EXC-1154).
func TestS3CompleteMultipart_RecordsTheUserMetadataOfTheUpload(t *testing.T) {
	f := newS3WriteFixture(t, CreateBucketRequest{}, nil)
	ctx := context.Background()
	complete := func(key string, metadata map[string]string) {
		t.Helper()
		ref, err := f.svc.S3CreateMultipart(ctx, testProjX, "photos", "FREE", key, "text/plain")
		if err != nil {
			t.Fatal(err)
		}
		f.store.addPart(ref.BackendID, 1, 10)
		if _, err := f.svc.S3CompleteMultipart(ctx, testProjX, "photos", "FREE", "o", S3Completion{Key: key, Ref: *ref, Parts: []S3Part{{1, "e"}}, Metadata: metadata}); err != nil {
			t.Fatal(err)
		}
	}
	complete("with.bin", map[string]string{"color": "blue"})
	complete("without.bin", nil)
	with, err := f.svc.S3Stat(ctx, testProjX, "photos", "with.bin")
	if err != nil || with.UserMetadata["color"] != "blue" || len(with.UserMetadata) != 1 {
		t.Fatalf("metadata of the joined object = %v, %v", with, err)
	}
	without, err := f.svc.S3Stat(ctx, testProjX, "photos", "without.bin")
	if err != nil || len(without.UserMetadata) != 0 {
		t.Fatalf("an upload with no metadata must have none: %v, %v", without, err)
	}
}
