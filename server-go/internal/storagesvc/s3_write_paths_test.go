package storagesvc

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// signerless is an object store that cannot sign links for the platform's own network.
type signerless struct{ ObjectStore }

// brokenSigner fails when asked to sign a staging link.
type brokenSigner struct{ *fakeObjectStore }

func (brokenSigner) InternalSignedPutURL(context.Context, string, string, string, string, int64, time.Duration) (string, error) {
	return "", errors.New("signer down")
}

func s3WriteService(t *testing.T, objects ObjectStore) *Service {
	t.Helper()
	svc := NewServiceWithObjectStore(newMemStore(), objects, nil)
	if _, err := svc.CreateBucket(context.Background(), testProjX, CreateBucketRequest{Name: "photos"}); err != nil {
		t.Fatal(err)
	}
	return svc
}

func TestS3BeginPut_FailsWithoutLeakingWhenTheStoreCannotSignAStagingLink(t *testing.T) {
	put := S3PutRequest{Key: "a.txt", MimeType: "text/plain", Size: 5}
	for name, store := range map[string]ObjectStore{
		"a store with no internal signer": signerless{newFakeObjectStore()},
		"a signer that fails":             brokenSigner{newFakeObjectStore()},
	} {
		svc := s3WriteService(t, store)
		ticket, err := svc.S3BeginPut(context.Background(), testProjX, "photos", "FREE", put)
		if err == nil || ticket != nil {
			t.Errorf("%s: ticket %v err %v", name, ticket, err)
		}
		if err != nil && strings.Contains(err.Error(), "http") {
			t.Errorf("%s: the error carries a link: %v", name, err)
		}
	}
}

func TestS3DiscardPut_RefusesAMissingBucket(t *testing.T) {
	svc := s3WriteService(t, newFakeObjectStore())
	if err := svc.S3DiscardPut(context.Background(), testProjX, "nobucket", "upl_1"); !errors.Is(err, ErrBucketNotFound) {
		t.Fatalf("err = %v", err)
	}
}

// crossProcessStore is a store that can also lock a project across replicas.
type crossProcessStore struct {
	*memStore
	lockErr  error
	held     atomic.Int32
	released atomic.Int32
}

func (c *crossProcessStore) LockProject(_ context.Context, _ string) (func(), error) {
	if c.lockErr != nil {
		return nil, c.lockErr
	}
	c.held.Add(1)
	return func() { c.released.Add(1) }, nil
}

func TestLockProject_TakesTheCrossProcessLockWhenTheStoreCanAndReleasesBothLocks(t *testing.T) {
	store := &crossProcessStore{memStore: newMemStore()}
	svc := NewServiceWithObjectStore(store, newFakeObjectStore(), nil)
	unlock, err := svc.lockProject(context.Background(), "confirm:p")
	if err != nil || store.held.Load() != 1 {
		t.Fatalf("held %d err %v", store.held.Load(), err)
	}
	unlock()
	if store.released.Load() != 1 {
		t.Fatal("the cross-process lock was not released")
	}
	again := make(chan struct{})
	var once sync.Once
	go func() {
		next, err := svc.lockProject(context.Background(), "confirm:p")
		if err == nil {
			once.Do(func() { close(again) })
			next()
		}
	}()
	select {
	case <-again:
	case <-time.After(2 * time.Second):
		t.Fatal("the in-process lock was still held after release")
	}
}

func TestLockProject_AFailedCrossProcessLockLeavesNothingHeldAndSaysWhy(t *testing.T) {
	busy := errors.New("pool busy")
	store := &crossProcessStore{memStore: newMemStore(), lockErr: busy}
	svc := NewServiceWithObjectStore(store, newFakeObjectStore(), nil)
	if _, err := svc.lockProject(context.Background(), "confirm:p"); !errors.Is(err, busy) || !strings.Contains(err.Error(), "confirm:p") {
		t.Fatalf("err = %v", err)
	}
	store.lockErr = nil
	done := make(chan error, 1)
	go func() {
		unlock, err := svc.lockProject(context.Background(), "confirm:p")
		if err == nil {
			unlock()
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the in-process lock leaked after a failed cross-process lock")
	}
}

func TestConfirmUpload_ASaturatedProjectLockRefusesBeforeCopying(t *testing.T) {
	busy := errors.New("pool busy")
	store := &crossProcessStore{memStore: newMemStore(), lockErr: busy}
	objects := newFakeObjectStore()
	svc := NewServiceWithObjectStore(store, objects, nil)
	bucket, err := svc.CreateBucket(context.Background(), testProjX, CreateBucketRequest{Name: "photos"})
	if err != nil {
		t.Fatal(err)
	}
	objects.put(testProjX, bucket.ID, stagingObjectKey("upl_1"), 5, "text/plain")
	if _, err := svc.S3ConfirmPut(context.Background(), testProjX, "photos", "FREE", "o", S3PutDone{Key: "a.txt", UploadID: "upl_1"}); !errors.Is(err, busy) {
		t.Fatalf("err = %v", err)
	}
	if objects.has(testProjX, bucket.ID, "a.txt") {
		t.Fatal("bytes were copied without the project lock")
	}
}

func TestR2_InternalSignedPutURLPinsTheKeyAndRefusesAnUnboundedUpload(t *testing.T) {
	c := newR2(t)
	link, err := c.InternalSignedPutURL(context.Background(), testProjABC, "files", "a.txt", "text/plain", 10, time.Minute)
	if err != nil || !strings.Contains(link, "projects/proj-abc/buckets/files/a.txt") {
		t.Fatalf("link %q err %v", link, err)
	}
	for name, call := range map[string]func() (string, error){
		"no content type": func() (string, error) {
			return c.InternalSignedPutURL(context.Background(), testProjABC, "files", "a.txt", "", 10, time.Minute)
		},
		"no length": func() (string, error) {
			return c.InternalSignedPutURL(context.Background(), testProjABC, "files", "a.txt", "text/plain", -1, time.Minute)
		},
		"a traversal key": func() (string, error) {
			return c.InternalSignedPutURL(context.Background(), testProjABC, "files", "../escape", "text/plain", 10, time.Minute)
		},
	} {
		if link, err := call(); err == nil || link != "" {
			t.Errorf("%s: link %q err %v", name, link, err)
		}
	}
}

// The gateway's own link takes an empty object; a customer's link (SignedPutURL) does not.
func TestR2_InternalSignedPutURLTakesAnEmptyObjectButTheCustomerLinkDoesNot(t *testing.T) {
	c := newR2(t)
	if _, err := c.InternalSignedPutURL(context.Background(), testProjABC, "files", "a.txt", "text/plain", 0, time.Minute); err != nil {
		t.Errorf("an empty object was not signed for the gateway: %v", err)
	}
	if _, _, err := c.SignedPutURL(context.Background(), testProjABC, "files", "a.txt", "text/plain", 0, 0); err == nil {
		t.Error("a customer link was signed for a length the signer cannot pin")
	}
}
