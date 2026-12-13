//go:build integration

package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/storagesvc"
)

// EXC-944 with a real platform Postgres and the real storage service over an in-memory object plane: a removal that
// keeps backups keeps the files, the storage catalogue still goes with the record so nothing serves them, and the
// retained purge clears them when the hold is due.
//
// Run: go test -tags=integration ./internal/service/ -run TestHeldFiles -v

const heldFilesProject = "proj-heldfiles"

type heldFilesWorld struct {
	store   *postgres.Store
	raw     *sql.DB
	storage *storagesvc.Service
	blobs   *memoryBlobPlane
	holder  *HeldProjectFiles
	purger  *ServiceBackupPurger
	bucket  string
	// siteBucket is a public bucket: its objects are served by key from the public origin.
	siteBucket string
}

func newHeldFilesWorld(t *testing.T, flagOn bool) *heldFilesWorld {
	t.Helper()
	pg := startRolePostgres(t)
	store, err := postgres.New(fmt.Sprintf("postgres://postgres:p@%s:%s/app?sslmode=disable", pg.host, pg.port))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := store.RelaxOrgGuardForTests(); err != nil {
		t.Fatal(err)
	}
	if err := store.DropContainerDefaultsForTests(); err != nil {
		t.Fatal(err)
	}
	raw, err := store.SeedDB()
	if err != nil {
		t.Fatal(err)
	}
	port := 5432
	if err := store.Create(&domain.DatabaseInstance{ProjectID: heldFilesProject, ProjectName: heldFilesProject, OrgID: "org-1", OwnerID: "u-1",
		DBType: domain.PostgreSQL, Tier: domain.Free, Namespace: "ns-held", DeploymentMode: domain.ModeK8s, Port: &port,
		DatabaseName: "appdb", Username: "u", Password: "p", Status: "ACTIVE"}); err != nil {
		t.Fatal(err)
	}
	w := &heldFilesWorld{store: store, raw: raw, blobs: newMemoryBlobPlane()}
	w.storage = storagesvc.NewServiceWithObjectStore(store, w.blobs, map[string]int64{"free": 1 << 30})
	flags := features.NewStatic()
	if flagOn {
		flags = features.NewStatic(features.HeldBackupWriter)
	}
	w.holder = NewHeldProjectFiles(store, store, flags, w.storage)
	w.purger = NewServiceBackupPurger(store, NewHeldFilesRemover(w.storage, &fakeBackupRemover{}))
	bucket, err := w.storage.CreateBucket(context.Background(), heldFilesProject, storagesvc.CreateBucketRequest{Name: "files"})
	if err != nil {
		t.Fatal(err)
	}
	w.bucket = bucket.ID
	site, err := w.storage.CreateBucket(context.Background(), heldFilesProject, storagesvc.CreateBucketRequest{Name: "site", Public: true})
	if err != nil {
		t.Fatal(err)
	}
	w.siteBucket = site.ID
	w.blobs.put("projects/" + heldFilesProject + "/buckets/" + site.ID + "/logo.png")
	w.blobs.put("projects/" + heldFilesProject + "/buckets/" + bucket.ID + "/a.txt")
	w.blobs.put("projects/" + heldFilesProject + "/buckets/" + bucket.ID + "/b.txt")
	w.blobs.put("projects/" + heldFilesProject + "tra/buckets/bkt_9/theirs.bin")
	return w
}

// remove is the tail of a removal that keeps its backups: the files step, then the record that takes the catalogue.
func (w *heldFilesWorld) remove(t *testing.T) bool {
	t.Helper()
	inst, err := w.store.FindByProjectID(heldFilesProject)
	if err != nil || inst == nil {
		t.Fatalf("project: %v", err)
	}
	held, err := w.holder.Hold(context.Background(), inst)
	if err != nil {
		t.Fatal(err)
	}
	if !held {
		if _, err := w.storage.PurgeProjectObjects(context.Background(), heldFilesProject); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.store.Delete(heldFilesProject); err != nil {
		t.Fatal(err)
	}
	return held
}

func (w *heldFilesWorld) filesLeft() int {
	return len(w.blobs.keysUnder("projects/" + heldFilesProject + "/"))
}

func (w *heldFilesWorld) makeDue(t *testing.T) {
	t.Helper()
	if _, err := w.raw.Exec(`UPDATE retained_service_backups SET retained_until = now() - interval '1 minute' WHERE kind = 'storage'`); err != nil {
		t.Fatal(err)
	}
}

func TestHeldFilesAreKeptButNotServedAndPurgedWhenDue(t *testing.T) {
	w := newHeldFilesWorld(t, true)
	ctx := context.Background()
	if !w.remove(t) {
		t.Fatal("the files are held")
	}
	if w.filesLeft() != 2 {
		t.Fatalf("held files stay in the object store, got %d", w.filesLeft())
	}
	// Served as if the bucket were gone.
	if _, err := w.storage.ListObjects(ctx, heldFilesProject, "files", storagesvc.ListObjectsRequest{}); !errors.Is(err, storagesvc.ErrBucketNotFound) {
		t.Fatalf("the storage API answers as if the bucket is gone, got %v", err)
	}
	if buckets, err := w.storage.ListBuckets(ctx, heldFilesProject); err != nil || len(buckets) != 0 {
		t.Fatalf("no bucket is listed: %v %v", buckets, err)
	}
	var quotaRows, bucketRows int
	_ = w.raw.QueryRow(`SELECT count(*) FROM storage_quota WHERE project_id = $1`, heldFilesProject).Scan(&quotaRows)
	_ = w.raw.QueryRow(`SELECT count(*) FROM storage_buckets WHERE project_id = $1`, heldFilesProject).Scan(&bucketRows)
	if quotaRows != 0 || bucketRows != 0 {
		t.Fatalf("held bytes count against no live project: quota=%d buckets=%d", quotaRows, bucketRows)
	}
	// Not due yet: the retained purge leaves them.
	if purged, err := w.purger.PurgeDue(ctx); err != nil || purged != 0 || w.filesLeft() != 2 {
		t.Fatalf("a hold that has not ended keeps its files: purged=%d err=%v left=%d", purged, err, w.filesLeft())
	}
	w.makeDue(t)
	if purged, err := w.purger.PurgeDue(ctx); err != nil || purged != 1 {
		t.Fatalf("a due hold is purged: purged=%d err=%v", purged, err)
	}
	if w.filesLeft() != 0 {
		t.Fatalf("expiry purges the files, left %d", w.filesLeft())
	}
	if n := len(w.blobs.keysUnder("projects/" + heldFilesProject + "tra/")); n != 1 {
		t.Fatal("a neighbouring project's files are untouched")
	}
	var records int
	_ = w.raw.QueryRow(`SELECT count(*) FROM retained_service_backups WHERE kind = 'storage'`).Scan(&records)
	if records != 0 {
		t.Fatal("the record goes with the files")
	}
}

func TestHeldFilesStayWhenThePurgeFailsAndGoOnTheRetry(t *testing.T) {
	w := newHeldFilesWorld(t, true)
	w.remove(t)
	w.makeDue(t)
	failing := &refusingBlobPlane{memoryBlobPlane: w.blobs, refuse: true}
	broken := NewServiceBackupPurger(w.store, NewHeldFilesRemover(storagesvc.NewServiceWithObjectStore(w.store, failing, nil), &fakeBackupRemover{}))
	if _, err := broken.PurgeDue(context.Background()); err == nil {
		t.Fatal("an unreachable store is a failed purge")
	}
	if w.filesLeft() != 2 {
		t.Fatal("a failed purge never drops files")
	}
	var records int
	_ = w.raw.QueryRow(`SELECT count(*) FROM retained_service_backups WHERE kind = 'storage'`).Scan(&records)
	if records != 1 {
		t.Fatal("the record stays for the retry")
	}
	if _, err := w.raw.Exec(`UPDATE retained_service_backups SET next_attempt_at = NULL`); err != nil {
		t.Fatal(err)
	}
	if purged, err := w.purger.PurgeDue(context.Background()); err != nil || purged != 1 || w.filesLeft() != 0 {
		t.Fatalf("the retry purges: purged=%d err=%v left=%d", purged, err, w.filesLeft())
	}
}

func TestWithTheFlagOffTheFilesAreDeletedAtRemoval(t *testing.T) {
	w := newHeldFilesWorld(t, false)
	if w.remove(t) {
		t.Fatal("flag off holds nothing")
	}
	if w.filesLeft() != 0 {
		t.Fatalf("today's behaviour: purged at removal, left %d", w.filesLeft())
	}
	var records int
	_ = w.raw.QueryRow(`SELECT count(*) FROM retained_service_backups`).Scan(&records)
	if records != 0 {
		t.Fatal("no record with the flag off")
	}
}

// publicURLServes says whether the public origin would serve the object: it serves the store key in the URL path as
// it stands in the object store, with no catalogue check, so this asks the object store, not the storage API.
func (w *heldFilesWorld) publicURLServes(t *testing.T, bucketID, key string) bool {
	t.Helper()
	url, err := w.blobs.PublicURL(heldFilesProject, bucketID, key)
	if err != nil {
		t.Fatal(err)
	}
	return len(w.blobs.keysUnder(strings.TrimPrefix(url, "https://blob/"))) > 0
}

func TestAPublicBucketsFilesAreNotReadableByTheirPublicURLAfterRemovalWhilePrivateOnesAreHeld(t *testing.T) {
	w := newHeldFilesWorld(t, true)
	if !w.publicURLServes(t, w.siteBucket, "logo.png") {
		t.Fatal("control: before removal the public URL serves the file")
	}
	if !w.remove(t) {
		t.Fatal("the files are held")
	}
	if w.publicURLServes(t, w.siteBucket, "logo.png") {
		t.Fatal("a public bucket's file must not be served after removal")
	}
	if n := len(w.blobs.keysUnder("projects/" + heldFilesProject + "/buckets/" + w.siteBucket + "/")); n != 0 {
		t.Fatalf("nothing of the public bucket is left: %d", n)
	}
	if w.filesLeft() != 2 {
		t.Fatalf("the private bucket's files are still held, got %d", w.filesLeft())
	}
}

// An older binary (after a rollback) reaches a due files record through the plain backup remover.
func TestARolledBackBinaryKeepsTheFilesRecordAndPurgesNothing(t *testing.T) {
	w := newHeldFilesWorld(t, true)
	w.remove(t)
	w.makeDue(t)
	old := NewServiceBackupPurger(w.store, NewBackupLocationRemover(StaticBackupStorage(&domain.S3Credentials{Bucket: "bk"}), AWSObjectDeleterFactory(true)))
	if _, err := old.PurgeDue(context.Background()); err == nil {
		t.Fatal("an older remover refuses the files record")
	}
	if w.filesLeft() != 2 || w.recordCount() != 1 {
		t.Fatalf("the files and the record stay: left=%d records=%d", w.filesLeft(), w.recordCount())
	}
}

// A server with no file storage (files == nil) must not drop the record either.
func TestAServerWithoutFileStorageKeepsADueFilesRecord(t *testing.T) {
	w := newHeldFilesWorld(t, true)
	w.remove(t)
	w.makeDue(t)
	noFiles := NewServiceBackupPurger(w.store, NewHeldFilesRemover(nil, &fakeBackupRemover{}))
	if _, err := noFiles.PurgeDue(context.Background()); err == nil {
		t.Fatal("without file storage the record is refused")
	}
	if w.filesLeft() != 2 || w.recordCount() != 1 {
		t.Fatalf("the files and the record stay: left=%d records=%d", w.filesLeft(), w.recordCount())
	}
	// Control: with file storage wired the same record purges.
	if _, err := w.raw.Exec(`UPDATE retained_service_backups SET next_attempt_at = NULL`); err != nil {
		t.Fatal(err)
	}
	if purged, err := w.purger.PurgeDue(context.Background()); err != nil || purged != 1 || w.filesLeft() != 0 || w.recordCount() != 0 {
		t.Fatalf("control: purged=%d err=%v", purged, err)
	}
}

func (w *heldFilesWorld) recordCount() int {
	var n int
	_ = w.raw.QueryRow(`SELECT count(*) FROM retained_service_backups WHERE kind = 'storage'`).Scan(&n)
	return n
}
