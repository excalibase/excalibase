package storagesvc

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
)

// EXC-419 — deleting a project drops its catalogue rows but leaves the bytes.
// Once the row is gone nothing names them: no bucket, no project, no listing.
// They are unreachable and billed forever, so the deletion has to clear the
// project's own object-store prefix itself.

func purgeableService(t *testing.T) (*Service, *memStore, *fakeObjectStore) {
	t.Helper()
	store := newMemStore()
	blobs := newFakeObjectStore()
	return NewServiceWithObjectStore(store, blobs, nil), store, blobs
}

// Both halves go: the objects a confirm recorded, and the ones an upload left
// behind without ever confirming.
func TestService_PurgeProjectObjects_RemovesConfirmedAndUnconfirmed(t *testing.T) {
	svc, store, blobs := purgeableService(t)
	ctx := context.Background()
	bucket, err := svc.CreateBucket(ctx, testProjX, CreateBucketRequest{Name: "files"})
	if err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	blobs.put(testProjX, bucket.ID, stagingObjectKey("upl_recorded"), 10, "text/plain")
	if _, err := svc.ConfirmUpload(ctx, testProjX, "files", "FREE", "u", ConfirmUploadRequest{
		Key: "recorded.txt", UploadID: "upl_recorded",
	}); err != nil {
		t.Fatalf("ConfirmUpload: %v", err)
	}
	// Bytes from an upload nobody confirmed: no row names them, and they sit
	// in the staging namespace until something clears it.
	blobs.put(testProjX, bucket.ID, stagingObjectKey("upl_abandoned"), 10, "application/octet-stream")

	deleted, err := svc.PurgeProjectObjects(ctx, testProjX)
	if err != nil {
		t.Fatalf("PurgeProjectObjects: %v", err)
	}
	if deleted != 2 {
		t.Errorf("deleted %d objects, want both", deleted)
	}
	if blobs.has(testProjX, bucket.ID, "recorded.txt") {
		t.Error("a confirmed object survived the project's deletion")
	}
	if blobs.has(testProjX, bucket.ID, stagingObjectKey("upl_abandoned")) {
		t.Error("a staged upload survived the project's deletion")
	}
	_ = store
}

// The prefix is the project's own: "proj-x" must never reach "proj-xtra".
func TestService_PurgeProjectObjects_LeavesNeighbouringPrefixAlone(t *testing.T) {
	svc, _, blobs := purgeableService(t)
	ctx := context.Background()
	mine, _ := svc.CreateBucket(ctx, testProjX, CreateBucketRequest{Name: "files"})
	neighbour, _ := svc.CreateBucket(ctx, testProjX+"tra", CreateBucketRequest{Name: "files"})
	blobs.put(testProjX, mine.ID, "mine.bin", 10, "text/plain")
	blobs.put(testProjX+"tra", neighbour.ID, "theirs.bin", 10, "text/plain")

	deleted, err := svc.PurgeProjectObjects(ctx, testProjX)
	if err != nil {
		t.Fatalf("PurgeProjectObjects: %v", err)
	}
	if deleted != 1 {
		t.Errorf("deleted %d objects, want only this project's one", deleted)
	}
	if !blobs.has(testProjX+"tra", neighbour.ID, "theirs.bin") {
		t.Fatal("a neighbouring project's object was deleted")
	}
}

// A purge that cannot finish says so, so the deletion stops before the record
// that names the prefix is removed.
func TestService_PurgeProjectObjects_ReportsFailure(t *testing.T) {
	svc, _, blobs := purgeableService(t)
	ctx := context.Background()
	bucket, _ := svc.CreateBucket(ctx, testProjX, CreateBucketRequest{Name: "files"})
	blobs.put(testProjX, bucket.ID, "a.bin", 10, "text/plain")
	blobs.deleteErr = errors.New("object store refuses deletes")

	if _, err := svc.PurgeProjectObjects(ctx, testProjX); err == nil {
		t.Fatal("a failed purge must not report success")
	}
}

// Running it again on a project that is already clear is success with nothing
// to do, so a retried deletion resumes rather than failing forever.
func TestService_PurgeProjectObjects_IsIdempotent(t *testing.T) {
	svc, _, blobs := purgeableService(t)
	ctx := context.Background()
	bucket, _ := svc.CreateBucket(ctx, testProjX, CreateBucketRequest{Name: "files"})
	blobs.put(testProjX, bucket.ID, "a.bin", 10, "text/plain")

	if _, err := svc.PurgeProjectObjects(ctx, testProjX); err != nil {
		t.Fatalf("first purge: %v", err)
	}
	deleted, err := svc.PurgeProjectObjects(ctx, testProjX)
	if err != nil {
		t.Fatalf("second purge: %v", err)
	}
	if deleted != 0 {
		t.Errorf("a clear project has nothing to delete, got %d", deleted)
	}
}

// A project id that could reach outside its own prefix is refused before
// anything is listed, let alone deleted.
func TestService_PurgeProjectObjects_RefusesUnsafeProjectID(t *testing.T) {
	svc, _, _ := purgeableService(t)
	for _, id := range []string{"", "../other", "a/b"} {
		if _, err := svc.PurgeProjectObjects(context.Background(), id); err == nil {
			t.Errorf("project id %q must be refused", id)
		}
	}
}

// The prefix carries a trailing slash, which is what keeps one project id
// from matching another that merely starts with it.
func TestProjectPrefix(t *testing.T) {
	got, err := projectPrefix("proj-x")
	if err != nil {
		t.Fatalf("projectPrefix: %v", err)
	}
	if want := "projects/proj-x/"; got != want {
		t.Fatalf("projectPrefix: got %q, want %q", got, want)
	}
	neighbour, err := projectPrefix("proj-xtra")
	if err != nil {
		t.Fatalf("projectPrefix: %v", err)
	}
	if strings.HasPrefix(neighbour, got) {
		t.Errorf("%q must not fall under %q", neighbour, got)
	}
}

// With no object store wired the purge says so rather than reporting that it
// cleared a project it never looked at.
func TestService_PurgeProjectObjects_RequiresObjectStore(t *testing.T) {
	svc := newLinkedService(newMemStore(), nil, nil)
	if _, err := svc.PurgeProjectObjects(context.Background(), testProjX); err == nil {
		t.Fatal("a purge with no object store must not report success")
	}
}

// A listing that cannot be taken is not an empty project.
func TestService_PurgeProjectObjects_ReportsListFailure(t *testing.T) {
	svc, _, blobs := purgeableService(t)
	blobs.listErr = errors.New("object store unreachable")
	if _, err := svc.PurgeProjectObjects(context.Background(), testProjX); err == nil {
		t.Fatal("a failed listing must not read as a clear project")
	}
}

// More objects than fit in one listing still all go.
func TestService_PurgeProjectObjects_WalksEveryPage(t *testing.T) {
	svc, _, blobs := purgeableService(t)
	ctx := context.Background()
	bucket, _ := svc.CreateBucket(ctx, testProjX, CreateBucketRequest{Name: "files"})
	const total = projectPurgePageSize + 25
	for i := 0; i < total; i++ {
		blobs.put(testProjX, bucket.ID, "obj-"+strconv.Itoa(i), 1, "text/plain")
	}

	deleted, err := svc.PurgeProjectObjects(ctx, testProjX)
	if err != nil {
		t.Fatalf("PurgeProjectObjects: %v", err)
	}
	if deleted != total {
		t.Errorf("deleted %d, want %d", deleted, total)
	}
	left, _ := blobs.ListKeysWithPrefix(ctx, "projects/"+testProjX+"/", 10)
	if len(left) != 0 {
		t.Errorf("objects left behind: %v", left)
	}
}

// A store that accepts deletes without removing anything is a fault, not a
// reason to list the same page forever.
func TestService_PurgeProjectObjects_StopsWhenDeletesDoNothing(t *testing.T) {
	svc, _, blobs := purgeableService(t)
	ctx := context.Background()
	bucket, _ := svc.CreateBucket(ctx, testProjX, CreateBucketRequest{Name: "files"})
	blobs.put(testProjX, bucket.ID, "stuck.bin", 10, "text/plain")
	blobs.ignoreDeletes = true

	_, err := svc.PurgeProjectObjects(ctx, testProjX)
	if err == nil || !strings.Contains(err.Error(), "did not converge") {
		t.Fatalf("want a non-convergence failure, got %v", err)
	}
}

// The purge works from the project's prefix, so everything under it goes —
// including the staging namespace, where an upload nobody confirmed sits. It
// is not a separate case in the code, and this is what says so.
func TestService_PurgeProjectObjects_ClearsTheStagingNamespaceToo(t *testing.T) {
	svc, _, blobs := purgeableService(t)
	ctx := context.Background()
	bucket, _ := svc.CreateBucket(ctx, testProjX, CreateBucketRequest{Name: "files"})
	other, _ := svc.CreateBucket(ctx, testProjX, CreateBucketRequest{Name: "media"})
	blobs.put(testProjX, bucket.ID, "live.bin", 10, "text/plain")
	blobs.put(testProjX, bucket.ID, stagingObjectKey("upl_1"), 10, "text/plain")
	blobs.put(testProjX, other.ID, stagingObjectKey("upl_2"), 10, "text/plain")

	deleted, err := svc.PurgeProjectObjects(ctx, testProjX)
	if err != nil {
		t.Fatalf("PurgeProjectObjects: %v", err)
	}
	if deleted != 3 {
		t.Errorf("deleted %d, want all three across both buckets", deleted)
	}
	for _, left := range []struct {
		bucketID, key string
	}{
		{bucket.ID, "live.bin"},
		{bucket.ID, stagingObjectKey("upl_1")},
		{other.ID, stagingObjectKey("upl_2")},
	} {
		if blobs.has(testProjX, left.bucketID, left.key) {
			t.Errorf("%q survived the project purge", left.key)
		}
	}
	remaining, _ := blobs.ListKeysWithPrefix(ctx, "projects/"+testProjX+"/", 10)
	if len(remaining) != 0 {
		t.Errorf("objects left under the project prefix: %v", remaining)
	}
}

// The delete the purge uses refuses a key outside the prefix it was given, so
// a listing that answered with something unexpected cannot become a delete
// somewhere else.
func TestService_PurgeProjectObjects_DeleteIsGuardedByThePrefix(t *testing.T) {
	blobs := newFakeObjectStore()
	ctx := context.Background()
	blobs.put("other-project", "bkt_9", "theirs.bin", 10, "text/plain")

	err := blobs.DeleteKey(ctx, "projects/"+testProjX+"/",
		fakeStoreKey("other-project", "bkt_9", "theirs.bin"))
	if err == nil {
		t.Fatal("a key outside the named prefix must be refused")
	}
	if !blobs.has("other-project", "bkt_9", "theirs.bin") {
		t.Error("the refused delete must not have happened")
	}
}

// EXC-944: a removed database's files are held, but a public bucket's objects are served by their store key with no
// catalogue check, so they must not outlive the removal. Only the public buckets' prefixes go.
func TestService_PurgePublicBucketObjects_ClearsPublicBucketsOnly(t *testing.T) {
	svc, _, blobs := purgeableService(t)
	ctx := context.Background()
	public, err := svc.CreateBucket(ctx, testProjX, CreateBucketRequest{Name: "site", Public: true})
	if err != nil {
		t.Fatal(err)
	}
	private, err := svc.CreateBucket(ctx, testProjX, CreateBucketRequest{Name: "files"})
	if err != nil {
		t.Fatal(err)
	}
	neighbour, _ := svc.CreateBucket(ctx, testProjX+"tra", CreateBucketRequest{Name: "site", Public: true})
	blobs.put(testProjX, public.ID, "logo.png", 10, "image/png")
	blobs.put(testProjX, public.ID, stagingObjectKey("upl_x"), 10, "image/png")
	blobs.put(testProjX, private.ID, "secret.txt", 10, "text/plain")
	blobs.put(testProjX+"tra", neighbour.ID, "theirs.png", 10, "image/png")

	deleted, err := svc.PurgePublicBucketObjects(ctx, testProjX)
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 2 || blobs.has(testProjX, public.ID, "logo.png") || blobs.has(testProjX, public.ID, stagingObjectKey("upl_x")) {
		t.Errorf("a public bucket's objects went: deleted=%d", deleted)
	}
	if !blobs.has(testProjX, private.ID, "secret.txt") {
		t.Error("a private bucket's object is held, not purged")
	}
	if !blobs.has(testProjX+"tra", neighbour.ID, "theirs.png") {
		t.Error("a neighbouring project is untouched")
	}
	if again, err := svc.PurgePublicBucketObjects(ctx, testProjX); err != nil || again != 0 {
		t.Errorf("idempotent: %d %v", again, err)
	}
}
