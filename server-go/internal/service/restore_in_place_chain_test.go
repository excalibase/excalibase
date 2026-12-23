package service

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1213: fail, fail, succeed. The backup the first failure names holds the
// customer's data and stays named until a restore has really succeeded.

// failingReplace replaces for real and then reports that it did not come up.
type failingReplace struct {
	InPlaceCluster
	fails int
}

func (c *failingReplace) ReplaceDatabase(ctx context.Context, inst *domain.DatabaseInstance, target map[string]interface{}) error {
	err := c.InPlaceCluster.ReplaceDatabase(ctx, inst, target)
	if err == nil && c.fails > 0 {
		c.fails--
		return errors.New("recovered database never became ready")
	}
	return err
}

func (c *failingReplace) DatabaseIdentity(ctx context.Context, inst *domain.DatabaseInstance) (string, bool, error) {
	return c.InPlaceCluster.(DatabaseIdentifier).DatabaseIdentity(ctx, inst)
}

// silentOnce answers no query the first time it is asked.
type silentOnce struct {
	DatabaseProbe
	asked bool
}

func (p *silentOnce) Probe(ctx context.Context, projectID string) error {
	if !p.asked {
		p.asked = true
		return errRestoreCut
	}
	return p.DatabaseProbe.Probe(ctx, projectID)
}

var namedBackup = regexp.MustCompile(`in backup ([A-Za-z0-9._:-]+)`)

func TestInPlaceRestore_TheFirstNamedBackupStaysNamedUntilARestoreSucceeds(t *testing.T) {
	for kind, build := range cutKinds() {
		for probe, answers := range map[string]bool{"answering": true, "silent": false} {
			t.Run(kind+"/"+probe, func(t *testing.T) { failFailSucceed(t, build(t), answers) })
		}
	}
}

func failFailSucceed(t *testing.T, r *cutRestore, answers bool) {
	t.Helper()
	failing := &failingReplace{InPlaceCluster: r.cluster, fails: 2}
	r.cluster = failing
	kept := failedFirstTime(t, r)

	answering := r.restorer.probe
	if !answers {
		r.restorer.probe = &silentOnce{DatabaseProbe: answering}
	}
	failing.fails = 1
	requireStillNamed(t, r, r.run(), kept)

	r.restorer.probe = answering
	if err := r.run(); err != nil {
		t.Fatalf("third: %v", err)
	}
	if row := r.row(t); row.Status != string(domain.StatusActive) || row.FailureReason != "" {
		t.Errorf("after success: %s %q", row.Status, row.FailureReason)
	}
}

// failedFirstTime is a restore whose replace and rollback both fail, and the
// backup it names.
func failedFirstTime(t *testing.T, r *cutRestore) string {
	t.Helper()
	err := r.run()
	row := r.row(t)
	named := namedBackup.FindStringSubmatch(row.FailureReason)
	if err == nil || named == nil || row.Status != string(domain.StatusRestoring) {
		t.Fatalf("first: %v, project %s %q", err, row.Status, row.FailureReason)
	}
	return named[1]
}

func requireStillNamed(t *testing.T, r *cutRestore, err error, kept string) {
	t.Helper()
	var outcome *InPlaceRestoreError
	if !errors.As(err, &outcome) || !strings.Contains(outcome.Public, kept) {
		t.Errorf("second answer: %v, want %s named", err, kept)
	}
	row := r.row(t)
	if row.Status != string(domain.StatusRestoring) || row.CurrentStep != domain.RestoreStepRestoreStopped {
		t.Errorf("after the failed retry: %s %s", row.Status, row.CurrentStep)
	}
	if !strings.Contains(row.FailureReason, kept) || strings.Count(row.FailureReason, "before this try") > 1 {
		t.Errorf("row lost %s or repeats itself: %q", kept, row.FailureReason)
	}
}

// Stopped, with a way back named: an interrupted try, an unreadable database
// and a refusal all leave the name where it is.
func TestInPlaceRestore_EveryStopOfARetryKeepsTheName(t *testing.T) {
	way := "the restore did not complete and the database could not be put back automatically; its data from just before the restore is in backup safety-0 — restore that backup into this project"
	for name, failure := range map[string]error{
		"unverified": unverified(errRestoreCut), "not replaced": ErrDatabaseNotReplaced, "failed": errors.New("never ready"),
	} {
		t.Run(name, func(t *testing.T) {
			project := stoppedProject()
			project.FailureReason = way
			w, restorer := newInPlaceWorld(t, project)
			w.replaceErrs = []error{failure}
			var outcome *InPlaceRestoreError
			if err := restorer.Restore(context.Background(), w, "proj-a", restoreAt()); !errors.As(err, &outcome) || !strings.Contains(outcome.Public, "safety-0") {
				t.Errorf("answer: %v", err)
			}
			if row, _ := w.instances.FindByProjectID("proj-a"); !strings.Contains(row.FailureReason, "safety-0") {
				t.Errorf("row: %q", row.FailureReason)
			}
			if len(w.targets) != 1 {
				t.Errorf("a stopped project is never put onto its new copy: %v", w.targets)
			}
		})
	}
}

// A platform that stopped between removing the container and its volume
// leaves the data with nothing serving it: it is started and copied before
// anything replaces it, and left alone when it cannot be.
func TestInPlaceRestore_DataWithoutAContainerIsNeverRemovedUncopied(t *testing.T) {
	for name, status := range map[string]domain.ProvisioningStage{"active": domain.StatusActive, "stopped": domain.StatusRestoring} {
		t.Run(name+"/starts", func(t *testing.T) { requireCopiedBeforeRemoval(t, dataWithoutContainer(t, status)) })
		t.Run(name+"/cannot start", func(t *testing.T) {
			r := dataWithoutContainer(t, status)
			host := mysqlHostOf(r)
			host.hostEngine.refuseStarts = true
			if err := r.run(); err == nil || host.emptied != 0 {
				t.Fatalf("data removed %d times: %v", host.emptied, err)
			}
		})
	}
}

func mysqlHostOf(r *cutRestore) *faultyMySQLHost {
	return r.cluster.(*HostMySQLBackupAdapter).docker.(*faultyMySQLHost)
}

// dataWithoutContainer is a single-host MySQL project whose volume is there
// and whose container is not.
func dataWithoutContainer(t *testing.T, status domain.ProvisioningStage) *cutRestore {
	t.Helper()
	r := hostMySQLCutRestore(t)
	row := r.row(t)
	row.Status, row.CurrentStep = string(status), ""
	if status == domain.StatusRestoring {
		row.CurrentStep = domain.RestoreStepRestoreStopped
	}
	if err := r.world.instances.Update(row); err != nil {
		t.Fatal(err)
	}
	delete(mysqlHostOf(r).hostEngine.containers, "excalibase-p1-mysql")
	return r
}

func requireCopiedBeforeRemoval(t *testing.T, r *cutRestore) {
	t.Helper()
	adapter := r.cluster.(*HostMySQLBackupAdapter)
	runs := func() int {
		listed, err := adapter.listRuns(context.Background(), "p1")
		if err != nil {
			t.Fatal(err)
		}
		return len(listed)
	}
	before, atFirstRemoval := runs(), -1
	mysqlHostOf(r).hostEngine.afterRemoveVolume = func() {
		if atFirstRemoval < 0 {
			atFirstRemoval = runs()
		}
	}
	if err := r.run(); err != nil || atFirstRemoval <= before {
		t.Errorf("err %v: %d copies before, %d when the data was removed", err, before, atFirstRemoval)
	}
}
