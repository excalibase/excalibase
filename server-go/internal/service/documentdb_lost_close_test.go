package service

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1399: a removal the bus never took is owed, and the record sync, which
// runs every 5 minutes, tells the engine without waiting for another change.

func (h *mongoUsersHarness) closeNoted() bool {
	_, found := h.vault.filed(documentCloseOwedVaultPath(mongoProject))
	return found
}

func (h *mongoUsersHarness) syncAll(t *testing.T) {
	t.Helper()
	if _, err := h.svc.BackfillDocumentEngineRecords(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// toldToDrop: the engine drops its cached record and closes what it streams.
func (p *policyEvents) toldToDrop() bool {
	record := slices.Index(p.kinds, domain.CredentialChangeKind)
	return record >= 0 && slices.Index(p.kinds[record:], domain.PermissionChangeKind) >= 0
}

// servedHarness has an engine record that serves twoCollections.
func servedHarness(t *testing.T) (*mongoUsersHarness, *versionedDocs, *policyEvents) {
	t.Helper()
	h, docs, events := changeHarness(t)
	if _, err := h.sync(); err != nil {
		t.Fatal(err)
	}
	events.kinds, docs.raised = nil, 0
	return h, docs, events
}

func removals() map[string]func(*mongoUsersHarness) error {
	return map[string]func(*mongoUsersHarness) error{
		"field taken out": func(h *mongoUsersHarness) error { return h.changeFields("orders", `{"remove":["email"]}`) },
		"field retyped": func(h *mongoUsersHarness) error {
			return h.changeFields("orders", `{"remove":["email"],"add":{"email":"int"}}`)
		},
		"switched off": func(h *mongoUsersHarness) error { return h.switchOff("items") },
		"the last one switched off": func(h *mongoUsersHarness) error {
			if err := h.switchOff("items"); err != nil {
				return err
			}
			return h.switchOff("orders")
		},
	}
}

func TestARemovalTheBusNeverTookIsToldByTheSync(t *testing.T) {
	for name, remove := range removals() {
		t.Run(name, func(t *testing.T) {
			h, docs, events := servedHarness(t)
			events.away = true
			if err := remove(h); err != nil {
				t.Fatalf("the removal is stored: %v", err)
			}
			h.syncAll(t)
			if !h.closeNoted() {
				t.Fatal("nothing says the engine is still to be told")
			}
			events.away, docs.raised = false, 0
			h.syncAll(t)
			assertPaid(t, h, docs, events)
			events.kinds, docs.raised = nil, 0
			h.syncAll(t)
			if events.closes() || docs.raised != 0 {
				t.Fatalf("paid twice: events %v raised %d", events.kinds, docs.raised)
			}
		})
	}
}

func assertPaid(t *testing.T, h *mongoUsersHarness, docs *versionedDocs, events *policyEvents) {
	t.Helper()
	if !events.toldToDrop() || docs.raised == 0 || h.closeNoted() {
		t.Fatalf("events %v raised %d noted %v", events.kinds, docs.raised, h.closeNoted())
	}
	if h.recordedCollections() != h.declaredNow(t) || !events.bounded {
		t.Fatalf("record %s bounded %v", h.recordedCollections(), events.bounded)
	}
}

func TestARemovalTheBusTookOwesNothing(t *testing.T) {
	h, _, events := servedHarness(t)
	if err := h.changeFields("orders", `{"remove":["email"]}`); err != nil {
		t.Fatal(err)
	}
	if !events.toldToDrop() || h.closeNoted() {
		t.Fatalf("events %v noted %v", events.kinds, h.closeNoted())
	}
}

func TestARemovalDoneTwiceStillCloses(t *testing.T) {
	for name, remove := range removals() {
		if name == "the last one switched off" {
			continue
		}
		t.Run(name, func(t *testing.T) {
			h, _, events := servedHarness(t)
			events.away = true
			if err := remove(h); err != nil {
				t.Fatal(err)
			}
			events.away = false
			if err := remove(h); err != nil || !events.toldToDrop() || h.closeNoted() {
				t.Fatalf("err %v events %v noted %v", err, events.kinds, h.closeNoted())
			}
		})
	}
}

// recordWriteDies stands for a platform that dies between the list and the record.
type recordWriteDies struct{ *fakeVault }

func (v recordWriteDies) Put(path string, data map[string]string) error {
	if path == documentRecordVaultPath(mongoProject) {
		panic("the platform died")
	}
	return v.fakeVault.Put(path, data)
}

func TestAnOwedCloseOfAHalfDoneSwitchOffIsPaidWithTheRecordRight(t *testing.T) {
	h, _, events := servedHarness(t)
	if err := h.switchOff("items"); err != nil {
		t.Fatal(err)
	}
	h.svc.SetVault(recordWriteDies{h.vault})
	func() {
		defer func() { _ = recover() }()
		_ = h.switchOff("orders")
	}()
	h.svc.SetVault(h.vault)
	events.kinds = nil
	h.syncAll(t)
	if !events.toldToDrop() || strings.Contains(h.recordedCollections(), "orders") || h.closeNoted() {
		t.Fatalf("events %v record %s noted %v", events.kinds, h.recordedCollections(), h.closeNoted())
	}
}

func TestAnOwedCloseWaitsForAnotherOperationToEnd(t *testing.T) {
	h, docs, events := servedHarness(t)
	events.away = true
	if err := h.changeFields("orders", `{"remove":["email"]}`); err != nil {
		t.Fatal(err)
	}
	events.away, docs.raised = false, 0
	_, release, err := h.svc.holdProject(context.Background(), mongoProject, OperationMongoUsers, requireActive)
	if err != nil {
		t.Fatal(err)
	}
	h.syncAll(t)
	release()
	if docs.raised != 0 || !h.closeNoted() {
		t.Fatalf("raised %d noted %v", docs.raised, h.closeNoted())
	}
	h.syncAll(t)
	if !events.toldToDrop() || h.closeNoted() {
		t.Fatalf("events %v noted %v", events.kinds, h.closeNoted())
	}
}

func TestAnOwedCloseThatFailsIsReportedAndTriedAgain(t *testing.T) {
	cases := map[string]func(h *mongoUsersHarness, docs *versionedDocs){
		"the version is not raised": func(_ *mongoUsersHarness, docs *versionedDocs) { docs.failRaise = 1 },
		"the note cannot be read":   func(h *mongoUsersHarness, _ *versionedDocs) { h.svc.SetVault(noteUnreadable{h.vault}) },
	}
	for name, breaks := range cases {
		t.Run(name, func(t *testing.T) {
			h, docs, events := servedHarness(t)
			events.away = true
			if err := h.changeFields("orders", `{"remove":["email"]}`); err != nil {
				t.Fatal(err)
			}
			events.away, docs.raised, events.kinds = false, 0, nil
			var reported []string
			h.svc.syncLog = func(format string, _ ...any) { reported = append(reported, format) }
			breaks(h, docs)
			h.syncAll(t)
			if events.closes() || !h.closeNoted() || !strings.Contains(strings.Join(reported, "\n"), "close owed") {
				t.Fatalf("events %v noted %v reported %v", events.kinds, h.closeNoted(), reported)
			}
			h.svc.SetVault(h.vault)
			docs.failRaise = 0
			h.syncAll(t)
			if !events.toldToDrop() || h.closeNoted() {
				t.Fatalf("events %v noted %v", events.kinds, h.closeNoted())
			}
		})
	}
}

// A database that hangs uses up the whole time of its project, so what is owed
// is paid before the database is asked anything.
func TestAnOwedCloseIsPaidWhileTheDatabaseHangs(t *testing.T) {
	h, docs, events := servedHarness(t)
	events.away = true
	if err := h.changeFields("orders", `{"remove":["email"]}`); err != nil {
		t.Fatal(err)
	}
	events.away, docs.raised, events.kinds = false, 0, nil
	h.svc.k8sClient = blockingExec{h.kube}
	h.svc.documentRecordBudget = 200 * time.Millisecond
	_ = returnsWithin(t, 5*time.Second, func() error { h.syncAll(t); return nil })
	assertPaid(t, h, docs, events)
}
