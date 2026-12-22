//go:build integration

package postgres

import (
	"context"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storagesvc"
)

func TestPgStorage_BucketAndObjectLifecycle(t *testing.T) { //NOSONAR sequential lifecycle scenario; splitting would obscure the flow
	s := testStore(t)
	ctx := context.Background()
	const project = "proj-store"

	// Create a bucket.
	now := time.Now().UTC()
	bkt := &storagesvc.Bucket{
		ID:           "bkt_1",
		ProjectID:    project,
		Name:         "files",
		Public:       true,
		FileSize:     1024,
		AllowedTypes: []string{"image/png"},
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := s.CreateBucket(ctx, bkt); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}

	// GetBucket round-trips.
	got, err := s.GetBucket(ctx, project, "files")
	if err != nil {
		t.Fatalf("GetBucket: %v", err)
	}
	if got == nil || got.Name != "files" || !got.Public {
		t.Fatalf("GetBucket mismatch: %+v", got)
	}

	// ListBuckets scoped to project.
	list, err := s.ListBuckets(ctx, project)
	if err != nil {
		t.Fatalf("ListBuckets: %v", err)
	}
	if len(list) != 1 {
		t.Errorf("ListBuckets: got %d, want 1", len(list))
	}

	// Create objects + quota.
	for _, k := range []string{"a.png", "b.png", "sub/c.png"} {
		obj := &storagesvc.Object{
			ID: "obj_" + k, BucketID: bkt.ID, Key: k, Size: 100,
			MimeType: "image/png", OwnerID: "u1", CreatedAt: now, UpdatedAt: now,
		}
		if err := s.CreateObject(ctx, obj); err != nil {
			t.Fatalf("CreateObject %s: %v", k, err)
		}
	}
	if err := s.AddQuotaBytes(ctx, project, 300); err != nil {
		t.Fatalf("AddQuotaBytes: %v", err)
	}
	if used, _ := s.GetQuotaBytes(ctx, project); used != 300 {
		t.Errorf("GetQuotaBytes: got %d, want 300", used)
	}

	// GetObject.
	one, err := s.GetObject(ctx, bkt.ID, "a.png")
	if err != nil || one == nil || one.Key != "a.png" {
		t.Fatalf("GetObject: %v / %+v", err, one)
	}

	// ListObjects all + prefix.
	all, _, err := s.ListObjects(ctx, bkt.ID, "", 100, "")
	if err != nil {
		t.Fatalf("ListObjects: %v", err)
	}
	if len(all) != 3 {
		t.Errorf("ListObjects all: got %d, want 3", len(all))
	}
	sub, _, err := s.ListObjects(ctx, bkt.ID, "sub/", 100, "")
	if err != nil {
		t.Fatalf("ListObjects prefix: %v", err)
	}
	if len(sub) != 1 {
		t.Errorf("ListObjects prefix: got %d, want 1", len(sub))
	}

	// Delete releases the row and its bytes together.
	removed, err := s.DeleteObjectAndReleaseQuota(ctx, project, bkt.ID, "a.png")
	if err != nil {
		t.Fatalf("DeleteObjectAndReleaseQuota: %v", err)
	}
	if !removed {
		t.Error("delete should report that a row was removed")
	}
	if gone, _ := s.GetObject(ctx, bkt.ID, "a.png"); gone != nil {
		t.Error("object should be gone after delete")
	}

	// DeleteBucket.
	if err := s.DeleteBucket(ctx, project, "files"); err != nil {
		t.Fatalf("DeleteBucket: %v", err)
	}
	if after, _ := s.GetBucket(ctx, project, "files"); after != nil {
		t.Error("bucket should be gone after delete")
	}
}

func TestPgStorage_GetBucket_NotFound(t *testing.T) {
	s := testStore(t)
	got, err := s.GetBucket(context.Background(), "nope", "missing")
	if err != nil {
		t.Fatalf("GetBucket err: %v", err)
	}
	if got != nil {
		t.Errorf("expected nil bucket, got %+v", got)
	}
}

func TestPgStorage_QuotaDeltaAccumulates(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	const project = "proj-quota"
	_ = s.AddQuotaBytes(ctx, project, 500)
	_ = s.AddQuotaBytes(ctx, project, -200)
	if used, _ := s.GetQuotaBytes(ctx, project); used != 300 {
		t.Errorf("quota accumulation: got %d, want 300", used)
	}
}

// A bucket is born active and can be marked deleting; the status survives a
// round-trip so an interrupted cascade is still visible after a restart.
func TestPgStorage_BucketStatusRoundTrips(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	const project = "proj-status"
	now := time.Now().UTC()
	if err := s.CreateBucket(ctx, &storagesvc.Bucket{
		ID: "bkt_status", ProjectID: project, Name: "assets",
		Status: storagesvc.BucketStatusActive, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	got, _ := s.GetBucket(ctx, project, "assets")
	if got == nil || got.Status != storagesvc.BucketStatusActive {
		t.Fatalf("new bucket should be active: %+v", got)
	}

	if err := s.SetBucketStatus(ctx, project, "assets", storagesvc.BucketStatusDeleting); err != nil {
		t.Fatalf("SetBucketStatus: %v", err)
	}
	got, _ = s.GetBucket(ctx, project, "assets")
	if got == nil || got.Status != storagesvc.BucketStatusDeleting {
		t.Fatalf("bucket should be deleting: %+v", got)
	}
	listed, _ := s.ListBuckets(ctx, project)
	if len(listed) != 1 || listed[0].Status != storagesvc.BucketStatusDeleting {
		t.Errorf("listed status: %+v", listed)
	}
	_ = s.DeleteBucket(ctx, project, "assets")
}

func TestPgStorage_SetBucketStatus_UnknownBucket(t *testing.T) {
	s := testStore(t)
	err := s.SetBucketStatus(context.Background(), "nope", "missing", storagesvc.BucketStatusDeleting)
	if err == nil {
		t.Error("marking a bucket that does not exist must fail")
	}
}

// EXC-404 follow-up, finding 3 — the object-listing prefix is a literal key
// prefix, not a pattern. A caller whose folder name contains % or _ must not
// see its neighbours' objects.
func TestPgStorage_ListObjectsPrefixIsLiteral(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	const project = "proj-prefix"
	now := time.Now().UTC()
	if err := s.CreateBucket(ctx, &storagesvc.Bucket{
		ID: "bkt_prefix", ProjectID: project, Name: "files", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	keys := []string{"a%b.txt", "axb.txt", "a_c.txt", "azc.txt"}
	for i, k := range keys {
		if err := s.CreateObject(ctx, &storagesvc.Object{
			ID: "obj_prefix_" + strconv.Itoa(i), BucketID: "bkt_prefix", Key: k,
			Size: 1, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatalf("CreateObject %q: %v", k, err)
		}
	}

	cases := map[string][]string{
		"a%": {"a%b.txt"},
		"a_": {"a_c.txt"},
	}
	for prefix, want := range cases {
		got, _, err := s.ListObjects(ctx, "bkt_prefix", prefix, 100, "")
		if err != nil {
			t.Fatalf("ListObjects %q: %v", prefix, err)
		}
		if len(got) != len(want) || (len(got) > 0 && got[0].Key != want[0]) {
			var keys []string
			for _, o := range got {
				keys = append(keys, o.Key)
			}
			t.Errorf("prefix %q matched %v, want %v", prefix, keys, want)
		}
	}
	_ = s.DeleteBucket(ctx, project, "files")
}

// The row and the bytes it was charged for go together, and a repeated delete
// neither fails nor releases the bytes twice.
func TestPgStorage_DeleteObjectReleasesQuotaExactlyOnce(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	const project = "proj-release"
	now := time.Now().UTC()
	if err := s.CreateBucket(ctx, &storagesvc.Bucket{
		ID: "bkt_release", ProjectID: project, Name: "files", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	if err := s.CreateObject(ctx, &storagesvc.Object{
		ID: "obj_release", BucketID: "bkt_release", Key: "a.bin", Size: 300,
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateObject: %v", err)
	}
	if err := s.AddQuotaBytes(ctx, project, 300); err != nil {
		t.Fatalf("AddQuotaBytes: %v", err)
	}

	removed, err := s.DeleteObjectAndReleaseQuota(ctx, project, "bkt_release", "a.bin")
	if err != nil || !removed {
		t.Fatalf("first delete: removed=%v err=%v", removed, err)
	}
	if used, _ := s.GetQuotaBytes(ctx, project); used != 0 {
		t.Errorf("quota after delete: got %d, want 0", used)
	}

	removed, err = s.DeleteObjectAndReleaseQuota(ctx, project, "bkt_release", "a.bin")
	if err != nil {
		t.Fatalf("repeat delete: %v", err)
	}
	if removed {
		t.Error("a repeated delete must not claim it removed a row")
	}
	if used, _ := s.GetQuotaBytes(ctx, project); used != 0 {
		t.Errorf("quota after repeat: got %d, want 0", used)
	}
	_ = s.DeleteBucket(ctx, project, "files")
}

// The storage reaper sweeps every project, so it needs the buckets of all of
// them, not one tenant's.
func TestPgStorage_ListAllBucketsSpansProjects(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	for _, b := range []*storagesvc.Bucket{
		{ID: "bkt_all_a", ProjectID: "proj-all-a", Name: "files", CreatedAt: now, UpdatedAt: now},
		{ID: "bkt_all_b", ProjectID: "proj-all-b", Name: "files", CreatedAt: now, UpdatedAt: now},
	} {
		if err := s.CreateBucket(ctx, b); err != nil {
			t.Fatalf("CreateBucket %s: %v", b.ID, err)
		}
	}
	all, err := s.ListAllBuckets(ctx)
	if err != nil {
		t.Fatalf("ListAllBuckets: %v", err)
	}
	seen := map[string]bool{}
	for _, b := range all {
		seen[b.ID] = true
	}
	if !seen["bkt_all_a"] || !seen["bkt_all_b"] {
		t.Errorf("both projects' buckets should be listed, got %d buckets", len(all))
	}
	_ = s.DeleteBucket(ctx, "proj-all-a", "files")
	_ = s.DeleteBucket(ctx, "proj-all-b", "files")
}

// EXC-405 follow-up, finding 5 — confirming the same key repeatedly charges
// the project once, and an overwrite moves the usage by the difference.
func TestPgStorage_RecordObjectChargesTheDelta(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	const project = "proj-delta"
	now := time.Now().UTC()
	if err := s.CreateBucket(ctx, &storagesvc.Bucket{
		ID: "bkt_delta", ProjectID: project, Name: "files", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	record := func(size int64) bool {
		t.Helper()
		ok, err := s.RecordObjectWithinQuota(ctx, project, &storagesvc.Object{
			ID: "obj_delta", BucketID: "bkt_delta", Key: "a.bin", Size: size,
			MimeType: "application/octet-stream", CreatedAt: now, UpdatedAt: now,
		}, 0)
		if err != nil {
			t.Fatalf("RecordObjectWithinQuota: %v", err)
		}
		return ok
	}

	for i := 0; i < 3; i++ {
		if !record(500) {
			t.Fatalf("confirm %d should have been recorded", i)
		}
	}
	if used, _ := s.GetQuotaBytes(ctx, project); used != 500 {
		t.Errorf("three identical confirms charged %d, want 500", used)
	}
	record(900)
	if used, _ := s.GetQuotaBytes(ctx, project); used != 900 {
		t.Errorf("after growing: got %d, want 900", used)
	}
	record(100)
	if used, _ := s.GetQuotaBytes(ctx, project); used != 100 {
		t.Errorf("after shrinking: got %d, want 100", used)
	}
	_ = s.DeleteBucket(ctx, project, "files")
}

// Finding 6 — the cap is enforced by the write that spends against it, so two
// confirms racing near the cap cannot both be admitted.
func TestPgStorage_RecordObjectConditionalOnCapUnderConcurrency(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	const project = "proj-race"
	const capBytes = 1000
	now := time.Now().UTC()
	if err := s.CreateBucket(ctx, &storagesvc.Bucket{
		ID: "bkt_race", ProjectID: project, Name: "files", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}

	// Two 600-byte objects against a 1000-byte cap: whatever the order, the
	// second one must lose.
	results := make(chan bool, 2)
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for _, key := range []string{"a.bin", "b.bin"} {
		wg.Add(1)
		go func(key string) {
			defer wg.Done()
			ok, err := s.RecordObjectWithinQuota(ctx, project, &storagesvc.Object{
				ID: "obj_" + key, BucketID: "bkt_race", Key: key, Size: 600,
				MimeType: "application/octet-stream", CreatedAt: now, UpdatedAt: now,
			}, capBytes)
			results <- ok
			errs <- err
		}(key)
	}
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("RecordObjectWithinQuota: %v", err)
		}
	}
	admitted := 0
	for ok := range results {
		if ok {
			admitted++
		}
	}
	if admitted != 1 {
		t.Errorf("exactly one confirm may be admitted under the cap, got %d", admitted)
	}
	if used, _ := s.GetQuotaBytes(ctx, project); used != 600 {
		t.Errorf("usage %d, want 600 — the cap must bound what was charged", used)
	}
	_ = s.DeleteBucket(ctx, project, "files")
}

// EXC-405 follow-up, finding 3 — a confirm and a delete of the same key take
// the same two rows. Taking them in opposite orders is a deadlock waiting for
// concurrent traffic: Postgres aborts one side with 40P01 and the caller sees
// a failure that has nothing to do with what it asked for. Both paths take
// the project's quota row first.
func TestPgStorage_ConcurrentConfirmAndDeleteDoNotDeadlock(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	const project = "proj-deadlock"
	const rounds = 40
	now := time.Now().UTC()
	if err := s.CreateBucket(ctx, &storagesvc.Bucket{
		ID: "bkt_deadlock", ProjectID: project, Name: "files", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}

	errs := make(chan error, 2*rounds)
	var wg sync.WaitGroup
	for i := 0; i < rounds; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, err := s.RecordObjectWithinQuota(ctx, project, &storagesvc.Object{
				ID: "obj_deadlock", BucketID: "bkt_deadlock", Key: "a.bin", Size: 100,
				MimeType: "application/octet-stream", CreatedAt: now, UpdatedAt: now,
			}, 0)
			errs <- err
		}()
		go func() {
			defer wg.Done()
			_, err := s.DeleteObjectAndReleaseQuota(ctx, project, "bkt_deadlock", "a.bin")
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent confirm and delete must not fail: %v", err)
		}
	}

	// Whatever the interleaving, the usage matches what is actually stored.
	row, err := s.GetObject(ctx, "bkt_deadlock", "a.bin")
	if err != nil {
		t.Fatalf("GetObject: %v", err)
	}
	used, err := s.GetQuotaBytes(ctx, project)
	if err != nil {
		t.Fatalf("GetQuotaBytes: %v", err)
	}
	want := int64(0)
	if row != nil {
		want = row.Size
	}
	if used != want {
		t.Errorf("quota %d does not match what is stored (%d)", used, want)
	}
	_ = s.DeleteBucket(ctx, project, "files")
}

func TestPgStorage_BucketAccessRoundTrips(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	access := storagesvc.BucketAccess{"authenticated": {Read: storagesvc.ScopeOwn, Write: storagesvc.ScopeOwn}}
	if err := s.CreateBucket(ctx, &storagesvc.Bucket{
		ID: "bkt_access", ProjectID: "proj-access", Name: "avatars", Access: access, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	defer func() { _ = s.DeleteBucket(ctx, "proj-access", "avatars") }()
	got, err := s.GetBucket(ctx, "proj-access", "avatars")
	if err != nil || got.Access["authenticated"].Write != storagesvc.ScopeOwn {
		t.Fatalf("created access: %+v, %v", got, err)
	}
	found, err := s.UpdateBucketAccess(ctx, "proj-access", "avatars", storagesvc.BucketAccess{"staff": {Write: storagesvc.ScopeAll}})
	if err != nil || !found {
		t.Fatalf("UpdateBucketAccess: %v, %v", found, err)
	}
	got, _ = s.GetBucket(ctx, "proj-access", "avatars")
	if _, stale := got.Access["authenticated"]; stale || got.Access["staff"].Write != storagesvc.ScopeAll {
		t.Fatalf("updated access: %+v", got.Access)
	}
	found, err = s.UpdateBucketAccess(ctx, "proj-access", "nope", storagesvc.BucketAccess{})
	if err != nil || found {
		t.Fatalf("unknown bucket: %v, %v", found, err)
	}
}

func TestPgStorage_BucketWithoutAccessReadsAsEmpty(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	if err := s.CreateBucket(ctx, &storagesvc.Bucket{
		ID: "bkt_noaccess", ProjectID: "proj-noaccess", Name: "files", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	defer func() { _ = s.DeleteBucket(ctx, "proj-noaccess", "files") }()
	got, err := s.GetBucket(ctx, "proj-noaccess", "files")
	if err != nil || got.Access == nil || len(got.Access) != 0 {
		t.Fatalf("want empty rules, got %+v, %v", got, err)
	}
}

// A second confirm for the same project waits for the first to release, on any
// connection; another project is not held up.
func TestPgStorage_LockProjectSerialisesOneName(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	release, err := s.LockProject(ctx, "confirm:proj-lock-a")
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.LockProject(ctx, "confirm:proj-lock-b")
	if err != nil {
		t.Fatalf("another project must not wait: %v", err)
	}
	other()

	acquired := make(chan struct{})
	go func() {
		again, err := s.LockProject(ctx, "confirm:proj-lock-a")
		if err == nil {
			again()
		}
		close(acquired)
	}()
	select {
	case <-acquired:
		t.Fatal("a second confirm for the same project got the lock while it was held")
	case <-time.After(300 * time.Millisecond):
	}
	release()
	select {
	case <-acquired:
	case <-time.After(5 * time.Second):
		t.Fatal("the lock was not handed on after release")
	}
}

// An object's S3 user metadata round-trips through its row; an overwrite replaces it, and a writer that sends none
// clears it, as a put replaces the bytes (EXC-1106).
func TestPgStorage_ObjectUserMetadataRoundTripsAndAnOverwriteReplacesIt(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	const project = "proj-meta"
	now := time.Now().UTC()
	bkt := &storagesvc.Bucket{ID: "bkt_meta", ProjectID: project, Name: "files", CreatedAt: now, UpdatedAt: now}
	if err := s.CreateBucket(ctx, bkt); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.DeleteBucket(ctx, project, "files") })
	record := func(id string, metadata map[string]string) {
		t.Helper()
		ok, err := s.RecordObjectWithinQuota(ctx, project, &storagesvc.Object{
			ID: id, BucketID: bkt.ID, Key: "m.txt", Size: 3, MimeType: "text/plain", CreatedAt: now, UpdatedAt: now, UserMetadata: metadata,
		}, 0)
		if err != nil || !ok {
			t.Fatalf("RecordObjectWithinQuota = %v, %v", ok, err)
		}
	}
	read := func() map[string]string {
		t.Helper()
		got, err := s.GetObject(ctx, bkt.ID, "m.txt")
		if err != nil || got == nil {
			t.Fatalf("GetObject = %v, %v", got, err)
		}
		return got.UserMetadata
	}
	record("obj_m1", map[string]string{"color": "blue", "city": "Hà Nội"})
	if got := read(); len(got) != 2 || got["color"] != "blue" || got["city"] != "Hà Nội" {
		t.Fatalf("round trip: %v", got)
	}
	record("obj_m2", map[string]string{"size": "xl"})
	if got := read(); len(got) != 1 || got["size"] != "xl" {
		t.Fatalf("an overwrite must replace the metadata, got %v", got)
	}
	record("obj_m3", nil)
	if got := read(); len(got) != 0 {
		t.Fatalf("an overwrite with none must clear it, got %v", got)
	}
}
