package storagesvc

import (
	"context"
	"errors"
	"sort"
	"sync"
	"testing"
	"time"
)

// fakeMultipart is the store's multipart state; Complete lands the joined size
// on the staging key, as a real store does.
type fakeMultipart struct {
	mu      sync.Mutex
	parts   map[string]map[int32]int64
	counter int
}

var multipartStores sync.Map

func (f *fakeObjectStore) multipart() *fakeMultipart {
	state, _ := multipartStores.LoadOrStore(f, &fakeMultipart{parts: map[string]map[int32]int64{}})
	return state.(*fakeMultipart)
}

func (f *fakeObjectStore) CreateMultipartUpload(_ context.Context, _, _, _, _ string) (string, error) {
	m := f.multipart()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.counter++
	id := "backend-" + string(rune('a'+m.counter))
	m.parts[id] = map[int32]int64{}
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
	f.put(projectID, bucketID, key, total, "text/plain")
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
	return nil
}

func (f *fakeObjectStore) ListMultipartParts(_ context.Context, _, _, _, uploadID string, after, limit int32) ([]MultipartPart, bool, error) {
	m := f.multipart()
	m.mu.Lock()
	defer m.mu.Unlock()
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
	if _, err := f.svc.S3CreateMultipart(ctx, testProjX, "photos", "a.txt", "text/plain"); err == nil {
		t.Fatal("a type the bucket does not take started an upload")
	}
	if _, err := f.svc.S3CreateMultipart(ctx, testProjX, "photos", ".staging/x", "image/png"); err == nil {
		t.Fatal("a staging key started an upload")
	}
	if _, err := f.svc.S3CreateMultipart(ctx, "other", "photos", "a.png", "image/png"); !errors.Is(err, ErrBucketNotFound) {
		t.Fatalf("another project's bucket: %v", err)
	}
	if f.store.multipart().counter != 0 {
		t.Fatal("a refused create reached the store")
	}
}

func TestS3PartLink_CountsWhatTheUploadHoldsAndLetsAPartNumberBeReplaced(t *testing.T) {
	f := newS3WriteFixture(t, CreateBucketRequest{FileSizeLimit: 100}, nil)
	ctx := context.Background()
	ref, err := f.svc.S3CreateMultipart(ctx, testProjX, "photos", "a.bin", "application/octet-stream")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.S3PartLink(ctx, testProjX, "photos", *ref, 1, 60); err != nil {
		t.Fatal(err)
	}
	f.store.addPart(ref.BackendID, 1, 60)
	if _, err := f.svc.S3PartLink(ctx, testProjX, "photos", *ref, 2, 41); !errors.Is(err, ErrEntityTooLarge) {
		t.Fatalf("a second part past the cap: %v", err)
	}
	if _, err := f.svc.S3PartLink(ctx, testProjX, "photos", *ref, 2, 40); err != nil {
		t.Fatalf("a second part at the cap: %v", err)
	}
	if _, err := f.svc.S3PartLink(ctx, testProjX, "photos", *ref, 1, 100); err != nil {
		t.Fatalf("replacing part 1 is counted by what it replaces: %v", err)
	}
	for _, bad := range []int32{0, MaxMultipartParts + 1} {
		var invalid *ValidationError
		if _, err := f.svc.S3PartLink(ctx, testProjX, "photos", *ref, bad, 1); !errors.As(err, &invalid) {
			t.Errorf("part %d: %v", bad, err)
		}
	}
}

func TestS3CompleteMultipart_RecordsThroughTheConfirmPathAndChargesTheQuota(t *testing.T) {
	f := newS3WriteFixture(t, CreateBucketRequest{}, map[string]int64{"free": 100})
	ctx := context.Background()
	ref, _ := f.svc.S3CreateMultipart(ctx, testProjX, "photos", "joined.txt", "text/plain")
	f.store.addPart(ref.BackendID, 1, 40)
	f.store.addPart(ref.BackendID, 2, 30)
	accepted, err := f.svc.S3CompleteMultipart(ctx, testProjX, "photos", "FREE", "s3key:k", S3Completion{Key: "joined.txt", Ref: *ref, Parts: []S3Part{{1, "e"}, {2, "e"}}})
	if err != nil || accepted.Size != 70 {
		t.Fatalf("complete = %+v, %v", accepted, err)
	}
	if _, err := f.svc.S3Stat(ctx, testProjX, "photos", "joined.txt"); err != nil {
		t.Fatalf("not recorded: %v", err)
	}
	over, _ := f.svc.S3CreateMultipart(ctx, testProjX, "photos", "over.txt", "text/plain")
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
	ref, _ := f.svc.S3CreateMultipart(ctx, testProjX, "photos", "a.bin", "text/plain")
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
