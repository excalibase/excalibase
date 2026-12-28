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
)

// EXC-1370: events are held off only where the restored database runs one copy. With more, the restart that
// gives them back moves the primary and MySQL then keeps them disabled, so those restores are left alone.

func giveCopies(t *testing.T, lab *mysqlAdapterLab, key string, copies int64) {
	t.Helper()
	if err := unstructured.SetNestedField(lab.mock.CRDs[key].Object, copies, "spec", "replicas"); err != nil {
		t.Fatal(err)
	}
}

func planCopies(lab *mysqlAdapterLab, copies int) {
	lab.adapter.plans.(*fakeRestorePlans).plan.Config.Instances = copies
}

// requireNoSettingsOfOurs says no settings object chooses for the scheduler and no server was asked about it.
func requireNoSettingsOfOurs(t *testing.T, lab *mysqlAdapterLab, clusterKey, own string) {
	t.Helper()
	requireOwnSettings(t, lab, clusterKey, own)
	for key, object := range lab.mock.CRDs {
		if object.GetKind() == "ConfigMap" && k8s.SetsScheduler(object) {
			t.Errorf("settings of ours were written: %s", key)
		}
	}
	if slices.Contains(lab.shut.statements, mysqlSchedulerSQL) {
		t.Error("waited for a restart with events on")
	}
}

func threeCopySource(t *testing.T) *mysqlAdapterLab {
	t.Helper()
	lab := newMySQLAdapterLab(t, sourceKeys()...)
	lab.liveSourceCluster(t)
	giveCopies(t, lab, sourceClusterKey, 3)
	return lab
}

func requireShutThenOpenedUntouched(t *testing.T, writes *clusterWrites) {
	t.Helper()
	if want := []string{"shut=true events=", "shut=false events="}; !slices.Equal(writes.seen, want) {
		t.Errorf("the cluster was written as %q, want %q", writes.seen, want)
	}
}

// In place, the safety copy put back, and both again after a plan move.
func TestThreeCopiesAreRestoredInPlaceWithoutSettingsOfOurs(t *testing.T) {
	for _, moved := range []bool{false, true} {
		t.Run(fmt.Sprintf("after a plan move=%v", moved), func(t *testing.T) {
			lab := newMySQLAdapterLab(t, sourceKeys()...)
			lab.liveSourceCluster(t)
			own := settingsNamed(lab, sourceClusterKey)
			if moved {
				own = movePlan(t, lab)
			}
			giveCopies(t, lab, sourceClusterKey, 3)
			writes := watchWrites(lab)
			for try := 1; try <= 2; try++ {
				replaceAgain(t, lab)
			}
			writes.seen = writes.seen[len(writes.seen)-1:]
			if err := admit(lab); err != nil {
				t.Fatalf("AdmitCustomers: %v", err)
			}
			requireShutThenOpenedUntouched(t, writes)
			requireNoSettingsOfOurs(t, lab, sourceClusterKey, own)
		})
	}
}

func TestThreeCopiesAreRetriedFromTheSavedDefinitionWithoutSettingsOfOurs(t *testing.T) {
	lab, kube := removalLab(t, 1)
	giveCopies(t, lab, sourceClusterKey, 3)
	own := settingsNamed(lab, sourceClusterKey)
	if err := replaceInPlace(lab); err == nil {
		t.Fatal("want the first run to die after the removal")
	}
	kube.refuse = 0
	replaceAgain(t, lab)
	if err := admit(lab); err != nil {
		t.Fatalf("AdmitCustomers: %v", err)
	}
	requireNoSettingsOfOurs(t, lab, sourceClusterKey, own)
}

// The copies of the new project are its plan's, whatever the source runs.
func TestANewProjectHoldsEventsByItsOwnCopies(t *testing.T) {
	for name, tc := range map[string]struct {
		source  int64
		planned int
		replay  bool
	}{
		"1 to 3":               {1, 3, false},
		"3 to 3":               {3, 3, false},
		"1 to 3 with a replay": {1, 3, true},
		"3 to 1":               {3, 1, false},
		"3 to 1 with a replay": {3, 1, true},
	} {
		t.Run(name, func(t *testing.T) {
			lab, writes := restoreAsNew(t, tc.source, tc.planned, tc.replay)
			own := k8s.MySQLConfigName(domain.NewInfraNames(restoredProject))
			if tc.planned == 1 {
				requireOwnSettings(t, lab, restoredClusterKey, own)
				if !strings.HasSuffix(writes.seen[0], "events=OFF") {
					t.Errorf("created as %q", writes.seen)
				}
				return
			}
			requireNoSettingsOfOurs(t, lab, restoredClusterKey, own)
			if strings.Contains(strings.Join(writes.seen, " "), "events=OFF") {
				t.Errorf("written as %q", writes.seen)
			}
		})
	}
}

// restoreAsNew restores a source of that many copies into a new project whose plan runs planned copies.
func restoreAsNew(t *testing.T, source int64, planned int, replay bool) (*mysqlAdapterLab, *clusterWrites) {
	t.Helper()
	lab, hour := newMySQLAdapterLab(t, sourceKeys()...), 7
	if replay {
		shipped := newMySQLShipLab(t)
		shipped.ship(t)
		lab, hour = shipped.mysqlAdapterLab, 12
	} else {
		lab.liveSourceCluster(t)
	}
	giveCopies(t, lab, sourceClusterKey, source)
	lab.restoreReady(t)
	planCopies(lab, planned)
	writes := watchWrites(lab)
	lab.shut.statements = nil
	req := restoreRequest(domain.RestoreRequest{TargetTime: zoned(at(hour, 45))})
	if _, err := lab.adapter.Restore(context.Background(), lab.source, req); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	return lab, writes
}

// heldThenGrown is a database whose cluster still reads the settings with events off and now runs three copies.
func heldThenGrown(t *testing.T) (*mysqlAdapterLab, string) {
	t.Helper()
	lab := newMySQLAdapterLab(t, sourceKeys()...)
	lab.liveSourceCluster(t)
	own := settingsNamed(lab, sourceClusterKey)
	replaceAgain(t, lab)
	giveCopies(t, lab, sourceClusterKey, 3)
	return lab, own
}

func TestARestoreOfThreeCopiesNamesItsOwnSettingsAgain(t *testing.T) {
	lab, own := heldThenGrown(t)
	replaceAgain(t, lab)
	if got := settingsNamed(lab, sourceClusterKey); got != own {
		t.Fatalf("rebuilt reading %s, want %s", got, own)
	}
}

func TestTheCopiesCheckGivesAnOpenDatabaseItsEventsBack(t *testing.T) {
	lab, own := heldThenGrown(t)
	openCluster(t, lab)
	held := settingsNamed(lab, sourceClusterKey)
	check := NewCopiesReconciler(CopiesReconcilerConfig{Instances: listedEarlier{rows: []*domain.DatabaseInstance{lab.source.Clone()}},
		Kube: lab.mock, Claimer: newInProcessOperationClaimer(), CopiesOn: func(context.Context) bool { return true }})

	lab.mock.UpdateCRDError = errForbidden
	if report := check.ReconcileOnce(context.Background()); len(report.Failed) != 1 {
		t.Fatalf("a refused write reported as %v", report.Failed)
	}
	if got := settingsNamed(lab, sourceClusterKey); got != held {
		t.Fatalf("reads %s after a refused write", got)
	}
	lab.mock.UpdateCRDError = nil
	for pass := 1; pass <= 2; pass++ {
		if report := check.ReconcileOnce(context.Background()); len(report.Failed) != 0 {
			t.Fatalf("pass %d: %v", pass, report.Failed)
		}
		requireOwnSettings(t, lab, sourceClusterKey, own)
	}
	requireNoSettingsOfOurs(t, lab, sourceClusterKey, own)
}

func TestTheCopiesCheckLeavesEventsAloneWhereTheOwnSettingsAreGone(t *testing.T) {
	lab, own := heldThenGrown(t)
	openCluster(t, lab)
	held := settingsNamed(lab, sourceClusterKey)
	delete(lab.mock.CRDs, strings.Replace(sourceSettingsKey, k8s.MySQLConfigName(lab.source.Infra), own, 1))
	cluster := lab.mock.CRDs[sourceClusterKey]
	if err := k8s.RemoveUnusedMySQLSettings(context.Background(), lab.mock, cluster); err == nil {
		t.Fatal("want the missing settings reported")
	}
	if got := settingsNamed(lab, sourceClusterKey); got != held {
		t.Errorf("named %s, which is not there", got)
	}
}

// A restore of three copies cut off by anything waits for no restart: nothing was held.
func TestThePassOnThreeCopiesOnlyWaitsForTheDatabaseToServe(t *testing.T) {
	lab := threeCopySource(t)
	replaceAgain(t, lab)
	if err := admit(lab); err != nil {
		t.Fatalf("AdmitCustomers: %v", err)
	}
	lab.shut.offPod = k8s.MySQLPodName(lab.source.Infra, 2)
	lab.shut.statements = nil
	if err := lab.adapter.FinishOpening(context.Background(), lab.source); err != nil {
		t.Fatalf("FinishOpening: %v", err)
	}
}

// The copies a restore decided on stay: nobody changes them while it runs.
func TestCopiesCannotChangeWhileARestoreRuns(t *testing.T) {
	svc, store, mock, inst := setupMySQLCopiesTest(t)
	inst.Status = string(domain.StatusRestoring)
	if err := store.Update(inst); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetCopies(context.Background(), inst.ProjectID, 3, AcceptWritePause); !errors.Is(err, ErrProjectNotActive) {
		t.Errorf("SetCopies = %v", err)
	}
	if got := runningMySQLCopies(t, mock, inst); got != 1 {
		t.Errorf("replicas = %d", got)
	}
}

// Three copies whose settings cannot be read: it is not known what they would start with, so nothing is removed.
func TestNothingOfThreeCopiesIsRemovedWhereTheSettingsCannotBeRead(t *testing.T) {
	lab := threeCopySource(t)
	delete(lab.mock.CRDs, sourceSettingsKey)
	if err := replaceInPlace(lab); !errors.Is(err, ErrDatabaseNotReplaced) {
		t.Fatalf("ReplaceDatabase = %v", err)
	}
	if slices.Contains(lab.mock.Calls, "DeleteCRD:"+sourceClusterKey) {
		t.Error("the database was removed")
	}
}

// A restore stopped with its database still shut: events stay off until somebody's opening write.
func TestTheCopiesCheckLeavesAShutDatabaseOnItsHeldSettings(t *testing.T) {
	for _, copies := range []int64{1, 3} {
		lab := replacedLab(t)
		giveCopies(t, lab, sourceClusterKey, copies)
		held := settingsNamed(lab, sourceClusterKey)
		if err := k8s.RemoveUnusedMySQLSettings(context.Background(), lab.mock, lab.mock.CRDs[sourceClusterKey]); err != nil {
			t.Fatalf("%d copies: %v", copies, err)
		}
		if got := settingsNamed(lab, sourceClusterKey); got != held {
			t.Errorf("%d copies: a shut database was given %s", copies, got)
		}
	}
}
