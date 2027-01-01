package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1532: the server stops while the operator fills the new database. The next restore goes through, and a database that
// customers were let into, or that cannot be read, is never removed without a copy.

// stoppedNotStarted is RestoreNotStarted for a project an earlier restore left stopped.
const stoppedNotStarted = "The restore did not start. This try changed nothing."

// secondClickWorld is a cnpgWorld whose database cannot be closed or copied while it is being filled.
type secondClickWorld struct {
	*cnpgWorld
	filling bool
	copies  int
}

func (w *secondClickWorld) TakeSafetyBackup(context.Context, *domain.DatabaseInstance) (string, error) {
	if w.filling {
		return "", errors.New("the backup did not complete")
	}
	w.copies++
	w.copied = w.rows
	return fmt.Sprintf("copy-%d", w.copies), nil
}

func (w *secondClickWorld) StopWrites(ctx context.Context, inst *domain.DatabaseInstance) error {
	if w.filling {
		return errors.Join(ErrNothingClosed, errInjectedStop)
	}
	return w.cnpgWorld.StopWrites(ctx, inst)
}

// NeverOpened asks the adapter, with the project's row under the names of the cluster.
func (w *secondClickWorld) NeverOpened(ctx context.Context, inst *domain.DatabaseInstance) (bool, error) {
	shut, ok := any(w.a).(ShutDatabase)
	if !ok {
		return false, nil
	}
	row := inst.Clone()
	row.Namespace, row.Infra = w.src.Namespace, w.src.Infra
	return shut.NeverOpened(ctx, row)
}

func (w *secondClickWorld) click(backupID string) error {
	req := restoreAt()
	req.BackupID = backupID
	err := w.restorer.Restore(context.Background(), w, "proj-a", req)
	w.look()
	return err
}

// stopWhileFilling runs a restore whose server stops once the new cluster is ordered, and the next server's first look.
func (w *secondClickWorld) stopWhileFilling(t *testing.T, backupID string) {
	t.Helper()
	made := w.made
	var left *domain.DatabaseInstance
	w.kube.before = func(string) {
		if w.made > made && left == nil {
			left = stopRowOf(t, w.inPlaceWorld).Clone()
			w.kube.dead = true
		}
	}
	if err := w.click(backupID); err == nil || left == nil {
		t.Fatalf("the server did not stop: %v", err)
	}
	// A stopped server writes nothing any more.
	if err := w.instances.Update(left); err != nil {
		t.Fatal(err)
	}
	w.kube.before, w.kube.dead, w.filling = nil, false, true
	w.loseLease()
	recoveryOf(w.inPlaceWorld, w.inPlaceWorld).RecoverInterruptedInPlaceRestores(context.Background())
	if row := stopRowOf(t, w.inPlaceWorld); row.CurrentStep != domain.RestoreStepRestoreStopped || !w.held() {
		t.Fatalf("left %s %s, shut %v", row.Status, row.CurrentStep, w.held())
	}
}

func (w *secondClickWorld) requireRunningFrom(t *testing.T, err error, backupID string) {
	t.Helper()
	row := stopRowOf(t, w.inPlaceWorld)
	if err != nil || row.Status != string(domain.StatusActive) || !w.open() || w.lost != 0 {
		t.Fatalf("project %s %q, open %v, %d rows lost: %v", row.Status, row.FailureReason, w.open(), w.lost, err)
	}
	from, _, _ := unstructured.NestedString(w.cluster().Object, "spec", "bootstrap", "recovery", "recoveryTarget", "backupID")
	if from != backupID {
		t.Errorf("restored from %q, want the backup chosen, %q", from, backupID)
	}
}

func forEachCNPG(t *testing.T, test func(t *testing.T, w *secondClickWorld)) {
	t.Helper()
	for _, documentDB := range []bool{false, true} {
		t.Run(fmt.Sprintf("documentdb=%v", documentDB), func(t *testing.T) {
			test(t, &secondClickWorld{cnpgWorld: newCNPGWorld(t, documentDB, 1)})
		})
	}
}

// publicOf is what the customer reads, and fails a sentence that says nothing was changed.
func publicOf(t *testing.T, err error) string {
	t.Helper()
	var said *InPlaceRestoreError
	if !errors.As(err, &said) {
		t.Fatalf("answer = %v", err)
	}
	if strings.Contains(strings.ToLower(said.Public), "nothing was changed") {
		t.Errorf("an earlier restore has removed the old database, and the customer reads %q", said.Public)
	}
	return said.Public
}

func TestTheNextRestoreAfterAServerStoppedWhileFillingGoesThrough(t *testing.T) {
	for _, chosen := range []string{"asked-1", "another-2"} {
		t.Run(chosen, func(t *testing.T) {
			forEachCNPG(t, func(t *testing.T, w *secondClickWorld) {
				w.stopWhileFilling(t, "asked-1")
				w.requireRunningFrom(t, w.click(chosen), chosen)
				if w.copies != 1 {
					t.Errorf("%d copies, want the one from before the first restore", w.copies)
				}
			})
		})
	}
}

func TestARestoreAfterTheFillingEndedByItselfGoesThrough(t *testing.T) {
	forEachCNPG(t, func(t *testing.T, w *secondClickWorld) {
		w.stopWhileFilling(t, "asked-1")
		w.filling = false
		w.requireRunningFrom(t, w.click("asked-1"), "asked-1")
	})
}

func TestTheFirstCopyStaysNamedWhenTheSecondRestoreStopsToo(t *testing.T) {
	forEachCNPG(t, func(t *testing.T, w *secondClickWorld) {
		w.stopWhileFilling(t, "asked-1")
		w.stopWhileFilling(t, "asked-1")
		if page := stopRowOf(t, w.inPlaceWorld).FailureReason; !strings.Contains(page, "in backup copy-1") {
			t.Errorf("the page no longer names the data from before: %q", page)
		}
		w.requireRunningFrom(t, w.click("asked-1"), "asked-1")
	})
}

// stopped leaves the project as a stopped restore does, with rows customers wrote and the cluster as given.
func (w *secondClickWorld) stopped(t *testing.T, change func(*unstructured.Unstructured), rollbackLog string) {
	t.Helper()
	row := stopRowOf(t, w.inPlaceWorld)
	row.Status, row.CurrentStep = string(domain.StatusRestoring), domain.RestoreStepRestoreStopped
	row.FailureReason, row.RollbackLog = fmt.Sprintf(RestoreHeldFormat, "older-1"), rollbackLog
	if err := w.instances.Update(row); err != nil {
		t.Fatal(err)
	}
	change(w.cluster())
	w.rows = 5
}

func setHBA(lines func(now []string) []string) func(*unstructured.Unstructured) {
	return func(cluster *unstructured.Unstructured) {
		path := []string{"spec", "postgresql", "pg_hba"}
		now, _, _ := unstructured.NestedStringSlice(cluster.Object, path...)
		_ = unstructured.SetNestedStringSlice(cluster.Object, lines(now), path...)
	}
}

func replaceCluster(with func(*unstructured.Unstructured) *unstructured.Unstructured) func(*unstructured.Unstructured) {
	return func(cluster *unstructured.Unstructured) { cluster.Object = with(cluster).Object }
}

// The worst case: each of these was open to customers, or may have been.
func TestADatabaseCustomersWereLetIntoIsNeverReplacedWithoutACopy(t *testing.T) {
	opened, err := withOpenedRecord("", "job-0")
	if err != nil {
		t.Fatal(err)
	}
	nothing := func(*unstructured.Unstructured) {}
	cases := map[string]struct {
		cluster     func(*unstructured.Unstructured)
		rollbackLog string
	}{
		"open":                             {cluster: nothing},
		"restored long ago":                {cluster: nothing, rollbackLog: opened},
		"closed only for a restore":        {cluster: replaceCluster(k8s.WithRestoreClosed)},
		"opened, then paused":              {cluster: func(c *unstructured.Unstructured) { c.SetAnnotations(map[string]string{"cnpg.io/hibernation": "on"}) }},
		"only the first of the two lines":  {cluster: setHBA(func(now []string) []string { return append([]string{k8s.UnmatchedHoldLines[0]}, now...) })},
		"only the second of the two lines": {cluster: setHBA(func(now []string) []string { return append([]string{k8s.UnmatchedHoldLines[1]}, now...) })},
		"a login before the two lines": {cluster: setHBA(func(now []string) []string {
			return slices.Concat([]string{"hostssl app app all scram-sha-256"}, k8s.UnmatchedHoldLines, now)
		})},
		"shut, but on record as opened": {cluster: replaceCluster(k8s.WithUnmatchedHold), rollbackLog: opened},
	}
	for name, c := range cases {
		for _, copyFails := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, copy fails %v", name, copyFails), func(t *testing.T) {
				forEachCNPG(t, func(t *testing.T, w *secondClickWorld) {
					w.stopped(t, c.cluster, c.rollbackLog)
					w.filling = copyFails
					err := w.click("asked-1")
					if w.lost != 0 {
						t.Fatalf("%d rows customers wrote are in no copy: %v", w.lost, err)
					}
					if copyFails {
						requireRefusedUntouched(t, w, err)
					} else if w.copies != 1 {
						t.Errorf("%d copies: %v", w.copies, err)
					}
				})
			})
		}
	}
}

func requireRefusedUntouched(t *testing.T, w *secondClickWorld, err error) {
	t.Helper()
	if said := publicOf(t, err); !strings.Contains(said, "in backup older-1") {
		t.Errorf("does not name the data from before: %q", said)
	}
	if w.removals != 0 {
		t.Errorf("removed %d databases", w.removals)
	}
}

// Whichever read fails first, nobody knows whether customers were let in.
func TestADatabaseThatCannotBeReadIsNotReplaced(t *testing.T) {
	forEachCNPG(t, func(t *testing.T, w *secondClickWorld) {
		w.stopped(t, replaceCluster(k8s.WithUnmatchedHold), "")
		w.kube.dead = true
		if never, err := w.NeverOpened(context.Background(), w.src); never || err == nil {
			t.Errorf("never opened %v, %v", never, err)
		}
	})
	for failing := 1; failing <= 4; failing++ {
		t.Run(fmt.Sprintf("read %d", failing), func(t *testing.T) {
			forEachCNPG(t, func(t *testing.T, w *secondClickWorld) {
				w.stopped(t, replaceCluster(k8s.WithUnmatchedHold), "")
				w.filling = true
				reads := 0
				w.kube.before = func(string) {
					reads++
					w.kube.dead = reads >= failing
				}
				requireRefusedUntouched(t, w, w.click("asked-1"))
			})
		})
	}
}

// The first server was only cut off: it opens the new database just before the next restore removes it.
func TestADatabaseOpenedJustBeforeItsRemovalIsKept(t *testing.T) {
	forEachCNPG(t, func(t *testing.T, w *secondClickWorld) {
		w.stopWhileFilling(t, "asked-1")
		w.filling = false
		removed, opened := w.removals, false
		w.atDelete(func() {
			if opened {
				return
			}
			opened = true
			if err := w.a.AdmitCustomers(context.Background(), w.src); err != nil {
				t.Fatal(err)
			}
		})
		said := publicOf(t, w.click("asked-1"))
		if !opened || w.removals != removed || w.lost != 0 {
			t.Errorf("opened %v, removed %d more, %d rows lost: %q", opened, w.removals-removed, w.lost, said)
		}
	})
}

// A restore that fails before it opened anything puts the old data back, without a copy of what nobody was let into.
func TestTheOldDataComesBackOverADatabaseThatNeverOpened(t *testing.T) {
	forEachCNPG(t, func(t *testing.T, w *secondClickWorld) {
		w.failOnce = map[string]error{"reapply-credentials": errInjectedStop}
		err := w.click("asked-1")
		w.requireRunningFrom(t, nil, "copy-1")
		var said *InPlaceRestoreError
		if !errors.As(err, &said) || !strings.Contains(said.Public, "backup copy-1") || w.copies != 1 {
			t.Errorf("%d copies, answer %v", w.copies, err)
		}
	})
}

// Every way a restore of a stopped project is refused: this try changed nothing, the one before it did.
func TestNoRefusalOfAStoppedProjectSaysNothingWasChanged(t *testing.T) {
	for name, arrange := range map[string]func(*inPlaceWorld){
		"the database does not answer": func(w *inPlaceWorld) { w.stopErr = errors.Join(ErrNothingClosed, errInjectedStop) },
		"it cannot be closed":          func(w *inPlaceWorld) { w.stopErr = errInjectedStop },
		"it cannot be copied":          func(w *inPlaceWorld) { w.backupErr = errInjectedStop },
		"the copy cannot be restored":  func(w *inPlaceWorld) { w.safetyTargetErr = errInjectedStop },
		"the last changes not stored":  func(w *inPlaceWorld) { w.replaceErrs = []error{notReplaced(ErrWALNotArchived)} },
		"it was not replaced":          func(w *inPlaceWorld) { w.replaceErrs = []error{notReplaced(errInjectedStop)} },
	} {
		t.Run(name, func(t *testing.T) {
			project := stoppedProject()
			project.FailureReason = fmt.Sprintf(RestoreHeldFormat, "older-1")
			w, restorer := newInPlaceWorld(t, project)
			arrange(w)
			if said := publicOf(t, restorer.Restore(context.Background(), w, "proj-a", restoreAt())); !strings.Contains(said, "older-1") {
				t.Errorf("does not name the data from before: %q", said)
			}
			if page := stopRowOf(t, w).FailureReason; strings.Contains(page, "nothing was changed") {
				t.Errorf("the project page says %q", page)
			}
		})
	}
}

// Two clicks at once on a project an earlier restore left stopped: one holds it, and the other is refused.
func TestOfTwoClicksAtOnceOnAStoppedProjectOneIsRefused(t *testing.T) {
	source := &fakeRevocations{}
	h, row := accessHarness(t, source, "")
	row.Status, row.CurrentStep = string(domain.StatusRestoring), domain.RestoreStepRestoreStopped
	if err := h.store.Update(row); err != nil {
		t.Fatal(err)
	}
	_, release, err := h.svc.HoldForInPlaceRestore(context.Background(), rotProject)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.svc.HoldForInPlaceRestore(context.Background(), rotProject); !errors.Is(err, storage.ErrProjectBusy) {
		t.Errorf("the second click: %v", err)
	}
	release()

	source.readErr = errInjectedStop
	_, _, err = h.svc.HoldForInPlaceRestore(context.Background(), rotProject)
	if said := publicOf(t, err); said != stoppedNotStarted {
		t.Errorf("said %q", said)
	}
}
