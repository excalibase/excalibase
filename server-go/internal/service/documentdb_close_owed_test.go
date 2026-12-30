package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1372: a narrowing that was not told to the engine to its end is owed,
// and the next change pays it.

const (
	narrowedList = `[{"name":"orders","fields":{"owner":"string"}},{"name":"items"}]`
	widerList    = `[{"name":"orders","fields":{"owner":"string"}},{"name":"items"},{"name":"notes"}]`
)

// halfNarrowed: email is out of the filed list, the engine record still serves it.
func halfNarrowed(t *testing.T) (*mongoUsersHarness, *versionedDocs, *policyEvents) {
	t.Helper()
	h, docs, events := changeHarness(t)
	if _, err := h.sync(); err != nil {
		t.Fatal(err)
	}
	h.svc.SetVault(recordWriteFails{h.vault})
	if err := h.declare(narrowedList); err == nil {
		t.Fatal("reported done")
	}
	h.svc.SetVault(h.vault)
	if !strings.Contains(h.recordedCollections(), "email") {
		t.Fatal("setup: the record is narrow already")
	}
	events.kinds, docs.raised = nil, 0
	return h, docs, events
}

func (h *mongoUsersHarness) recordedCollections() string {
	return h.vault.data[documentRecordVaultPath(mongoProject)][domain.CredentialCollectionsKey]
}

func TestARefusedSwitchOnThatNarrowsTheRecordClosesOpenSubscriptions(t *testing.T) {
	h, docs, events := halfNarrowed(t)
	err := h.switchOn("orders", ownerFields)
	if !errors.Is(err, ErrCollectionAlreadyLive) || strings.Contains(h.recordedCollections(), "email") {
		t.Fatalf("err %v record %s", err, h.recordedCollections())
	}
	if !events.closes() || docs.raised != 2 {
		t.Fatalf("events %v raised %d", events.kinds, docs.raised)
	}
}

func TestASecondTryOfAHalfDoneNarrowingClosesOpenSubscriptions(t *testing.T) {
	h, _, events := halfNarrowed(t)
	if err := h.declare(narrowedList); err != nil || !events.closes() {
		t.Fatalf("err %v events %v", err, events.kinds)
	}
}

func TestASecondRaiseThatFailedIsRaisedByTheSameListAgain(t *testing.T) {
	h, docs, events := changeHarness(t)
	docs.failRaise = 2
	if err := h.declare(narrowedList); err == nil {
		t.Fatal("reported done")
	}
	events.kinds, docs.raised, docs.failRaise = nil, 0, 0
	if err := h.declare(narrowedList); err != nil || !events.closes() || docs.raised != 2 {
		t.Fatalf("again: err %v events %v raised %d", err, events.kinds, docs.raised)
	}
	events.kinds, docs.raised = nil, 0
	if err := h.declare(widerList); err != nil || events.closes() || docs.raised != 0 {
		t.Fatalf("once paid, an addition: err %v events %v raised %d", err, events.kinds, docs.raised)
	}
}

func TestAnotherAdminsChangePaysAnOwedClose(t *testing.T) {
	h, docs, events := changeHarness(t)
	docs.failRaise = 2
	if err := h.declare(narrowedList); err == nil {
		t.Fatal("reported done")
	}
	events.kinds, docs.raised, docs.failRaise = nil, 0, 0
	if err := h.switchOn("notes", ownerFields); err != nil || !events.closes() {
		t.Fatalf("err %v events %v", err, events.kinds)
	}
}

// panicsOnDeclaration stands for a platform that dies while it files the list.
type panicsOnDeclaration struct{ *fakeVault }

func (v panicsOnDeclaration) Put(path string, data map[string]string) error {
	if path == documentCollectionsVaultPath(mongoProject) {
		panic("the platform died")
	}
	return v.fakeVault.Put(path, data)
}

func TestANarrowingThatDiedHalfWayIsRaisedByTheNextTry(t *testing.T) {
	h, docs, events := changeHarness(t)
	h.svc.SetVault(panicsOnDeclaration{h.vault})
	func() {
		defer func() { _ = recover() }()
		_ = h.declare(narrowedList)
	}()
	h.svc.SetVault(h.vault)
	events.kinds, docs.raised = nil, 0
	if err := h.declare(twoCollections); err != nil || !events.closes() {
		t.Fatalf("err %v events %v raised %d", err, events.kinds, docs.raised)
	}
}

// noteFails is a vault that refuses the note of an owed close.
type noteFails struct{ *fakeVault }

func (v noteFails) Put(path string, data map[string]string) error {
	if path == documentCloseOwedVaultPath(mongoProject) {
		return errors.New("no space left on device")
	}
	return v.fakeVault.Put(path, data)
}

func TestAVaultThatRefusesTheNoteOfACloseFilesNothing(t *testing.T) {
	h, _, _ := changeHarness(t)
	before := h.declaredNow(t)
	h.svc.SetVault(noteFails{h.vault})
	if err := h.declare(narrowedList); err == nil || h.declaredNow(t) != before {
		t.Fatalf("err %v declared %s", err, h.declaredNow(t))
	}
}

// noteStays is a vault that cannot remove the note.
type noteStays struct{ *fakeVault }

func (v noteStays) Delete(path string) error {
	if path == documentCloseOwedVaultPath(mongoProject) {
		return errors.New("vault down")
	}
	return v.fakeVault.Delete(path)
}

func TestANoteThatCannotBeRemovedOnlyClosesOnceMore(t *testing.T) {
	h, _, events := changeHarness(t)
	h.svc.SetVault(noteStays{h.vault})
	if err := h.declare(narrowedList); err != nil || !events.closes() {
		t.Fatalf("err %v events %v", err, events.kinds)
	}
	h.svc.SetVault(h.vault)
	events.kinds = nil
	if err := h.declare(widerList); err != nil || !events.closes() {
		t.Fatalf("err %v events %v", err, events.kinds)
	}
}

// ctxDocs honours the context as the real store does.
type ctxDocs struct {
	*versionedDocs
	raises, bounded int
}

func (c *ctxDocs) BumpPermissionVersion(ctx context.Context, projectID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.raises++
	if _, ok := ctx.Deadline(); ok {
		c.bounded = c.raises
	}
	return c.versionedDocs.BumpPermissionVersion(ctx, projectID)
}

// cancelsOnPut is a browser that goes away while the list is written.
type cancelsOnPut struct {
	*fakeVault
	cancel context.CancelFunc
}

func (v cancelsOnPut) Put(path string, data map[string]string) error {
	if path == documentCollectionsVaultPath(mongoProject) {
		v.cancel()
	}
	return v.fakeVault.Put(path, data)
}

func TestACancelledRequestStillRaisesTheSecondTimeAndNotForever(t *testing.T) {
	h, docs, events := changeHarness(t)
	store := &ctxDocs{versionedDocs: docs}
	h.svc.SetDocumentPermissions(store)
	ctx, cancel := context.WithCancel(context.Background())
	h.svc.SetVault(cancelsOnPut{h.vault, cancel})
	_ = h.svc.DeclareDocumentCollections(ctx, mongoProject, narrowedList)
	if !events.closes() || store.raises != 2 {
		t.Fatalf("events %v raises %d", events.kinds, store.raises)
	}
	if store.bounded != 2 {
		t.Fatal("the detached raise has no time limit")
	}
}

// noteUnreadable is a vault that does not answer for the note.
type noteUnreadable struct{ *fakeVault }

func (v noteUnreadable) Get(path string) (map[string]string, error) {
	if path == documentCloseOwedVaultPath(mongoProject) {
		return nil, errors.New("vault down")
	}
	return v.fakeVault.Get(path)
}

func TestANoteThatCannotBeReadFilesNothing(t *testing.T) {
	h, _, _ := changeHarness(t)
	before := h.declaredNow(t)
	h.svc.SetVault(noteUnreadable{h.vault})
	err := h.declare(widerList)
	refused := h.switchOn("orders", ownerFields)
	h.svc.SetVault(h.vault)
	if err == nil || refused == nil || errors.Is(refused, ErrCollectionAlreadyLive) || h.declaredNow(t) != before {
		t.Fatalf("err %v switch %v declared %s", err, refused, h.declaredNow(t))
	}
}
