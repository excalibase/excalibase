package service

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/types"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-1213: fail, fail, succeed. The backup the first failure names holds the
// customer's data and stays named until a restore has really succeeded.

// failingReplace replaces for real and then reports that it did not come up.
type failingReplace struct {
	InPlaceCluster
	fails int
	built func()
}

func (c *failingReplace) ReplaceDatabase(ctx context.Context, inst *domain.DatabaseInstance, target map[string]interface{}) error {
	err := c.InPlaceCluster.ReplaceDatabase(ctx, inst, target)
	if c.built != nil {
		c.built()
	}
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
	// A container that is there and stopped is started, copied and replaced.
	t.Run("stopped container", func(t *testing.T) {
		r := dataWithoutContainer(t, domain.StatusRestoring)
		mysqlHostOf(r).hostEngine.containers["excalibase-p1-mysql"] = false
		requireCopiedBeforeRemoval(t, r)
	})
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

// However many retries fail, each sentence is said once and two copies are
// named: the first and the newest.
func TestInPlaceRestore_ManyFailedRetriesNameTheFirstCopyAndTheNewest(t *testing.T) {
	for name, start := range map[string]struct {
		project  *domain.DatabaseInstance
		firstEnd []error
	}{
		"not put back":            {inPlaceProject(), []error{errors.New("never ready"), errors.New("never ready")}},
		"unverified":              {inPlaceProject(), []error{unverified(errRestoreCut)}},
		"stopped with none named": {stoppedProject(), []error{errors.New("never ready")}},
	} {
		t.Run(name, func(t *testing.T) {
			w, restorer := newInPlaceWorld(t, start.project)
			numbered := &numberedCopies{inPlaceWorld: w}
			w.replaceErrs = start.firstEnd
			_ = restorer.Restore(context.Background(), numbered, "proj-a", restoreAt())
			requireNames(t, w, "safety-1")
			var last error
			for range 3 {
				w.replaceErrs = []error{errors.New("never ready")}
				last = restorer.Restore(context.Background(), numbered, "proj-a", restoreAt())
			}
			row := requireNames(t, w, "safety-1", "safety-4")
			var outcome *InPlaceRestoreError
			if !errors.As(last, &outcome) || outcome.Public != row {
				t.Errorf("answer %v, row %q", last, row)
			}
		})
	}
}

// requireNames holds the row to exactly these copies and no sentence twice.
func requireNames(t *testing.T, w *inPlaceWorld, copies ...string) string {
	t.Helper()
	row, _ := w.instances.FindByProjectID("proj-a")
	var named []string
	for _, match := range rowBackupPattern.FindAllStringSubmatch(row.FailureReason, -1) {
		named = append(named, strings.TrimSuffix(match[1], "."))
	}
	seen := map[string]bool{}
	for _, sentence := range strings.Split(row.FailureReason, ". ") {
		if seen[sentence] {
			t.Errorf("said twice: %q", row.FailureReason)
		}
		seen[sentence] = true
	}
	if !slices.Equal(named, copies) {
		t.Errorf("names %v, want %v: %q", named, copies, row.FailureReason)
	}
	return row.FailureReason
}

type numberedCopies struct {
	*inPlaceWorld
	taken int
}

func (n *numberedCopies) TakeSafetyBackup(context.Context, *domain.DatabaseInstance) (string, error) {
	n.taken++
	return fmt.Sprintf("safety-%d", n.taken), nil
}

// The copy is named on the row before anything is replaced: an end that
// records nothing, a restart, leaves it named.
func TestInPlaceRestore_TheCopyIsNamedBeforeAnythingIsReplaced(t *testing.T) {
	w, restorer := newInPlaceWorld(t, inPlaceProject())
	named := &rowAtReplace{inPlaceWorld: w}
	if err := restorer.Restore(context.Background(), named, "proj-a", restoreAt()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(named.reason, "safety-1") {
		t.Errorf("the row read %q while the database was replaced", named.reason)
	}
	if row, _ := w.instances.FindByProjectID("proj-a"); row.FailureReason != "" {
		t.Errorf("a restore that succeeded leaves %q", row.FailureReason)
	}
}

type rowAtReplace struct {
	*inPlaceWorld
	reason string
}

func (r *rowAtReplace) ReplaceDatabase(ctx context.Context, inst *domain.DatabaseInstance, target map[string]interface{}) error {
	row, _ := r.instances.FindByProjectID(inst.ProjectID)
	r.reason = row.FailureReason
	return r.inPlaceWorld.ReplaceDatabase(ctx, inst, target)
}

// Data that is there and cannot be copied is left alone, on every try.
func TestInPlaceRestore_DataThatCannotBeCopiedIsNeverRemoved(t *testing.T) {
	refusals := map[string]func(*testing.T) (*cutRestore, func() int){
		"mysql, container stopped, cannot start": func(t *testing.T) (*cutRestore, func() int) {
			r := dataWithoutContainer(t, domain.StatusRestoring)
			host := mysqlHostOf(r)
			host.hostEngine.containers["excalibase-p1-mysql"] = false
			host.hostEngine.refuseStarts = true
			return r, func() int { return host.emptied }
		},
		"mysql, a start that fails once leaves a container": func(t *testing.T) (*cutRestore, func() int) {
			r := dataWithoutContainer(t, domain.StatusRestoring)
			host := mysqlHostOf(r)
			host.hostEngine.refuseStarts = true
			return r, func() int { return host.emptied }
		},
		"postgres, container stopped, cannot start":   stoppedPostgres(false),
		"documentdb, container stopped, cannot start": stoppedPostgres(true),
	}
	for name, build := range refusals {
		t.Run(name, func(t *testing.T) {
			r, removals := build(t)
			for try := 1; try <= 4; try++ {
				if err := r.run(); err == nil || removals() != 0 {
					t.Fatalf("try %d: %v, data removed %d times", try, err, removals())
				}
			}
		})
	}
}

func stoppedPostgres(documentDB bool) func(*testing.T) (*cutRestore, func() int) {
	return func(t *testing.T) (*cutRestore, func() int) {
		t.Helper()
		r := hostPostgresCutRestore(documentDB)(t)
		host := r.cluster.(*DockerBackupAdapter).docker.(*faultyPostgresHost)
		row := r.row(t)
		row.Status, row.CurrentStep = string(domain.StatusRestoring), domain.RestoreStepRestoreStopped
		if err := r.world.instances.Update(row); err != nil {
			t.Fatal(err)
		}
		host.running[provisioner.DatabaseContainerName("dk-1")] = false
		host.cannotStart = true
		return r, func() int { return host.removals }
	}
}

// uncopyable is a database that can be neither copied nor started, as one a
// failed restore built and that never became ready.
type uncopyable struct {
	InPlaceCluster
}

func (u *uncopyable) TakeSafetyBackup(context.Context, *domain.DatabaseInstance) (string, error) {
	return "", errRestoreCut
}

func (u *uncopyable) DatabaseIdentity(ctx context.Context, inst *domain.DatabaseInstance) (string, bool, error) {
	return u.InPlaceCluster.(DatabaseIdentifier).DatabaseIdentity(ctx, inst)
}

// The double failure leaves a broken database of ours and names the copy from
// before it. The customer does as the row says and it works.
func TestInPlaceRestore_ABrokenDatabaseARestoreBuiltDoesNotBlockTheWayBack(t *testing.T) {
	for kind, build := range cutKinds() {
		t.Run(kind, func(t *testing.T) {
			r := build(t)
			standing := r.cluster
			r.cluster = &failingReplace{InPlaceCluster: standing, fails: 2, built: asAPIServer(r)}
			kept := failedFirstTime(t, r)

			r.cluster = &uncopyableSilent{uncopyable{InPlaceCluster: standing}}
			if err := r.run(); err != nil {
				t.Fatalf("restoring %s: %v", kept, err)
			}
			if row := r.row(t); row.Status != string(domain.StatusActive) || row.FailureReason != "" {
				t.Errorf("after success: %s %q", row.Status, row.FailureReason)
			}
		})
	}
}

// Without the fact that the database there is ours, a copy is mandatory: the
// original that never went, and a record that was lost.
func TestInPlaceRestore_ADatabaseNotKnownToBeOursIsNeverReplacedUncopied(t *testing.T) {
	lose := map[string]func(*domain.DatabaseInstance){
		"record lost":       func(row *domain.DatabaseInstance) { row.RollbackLog = "" },
		"record unreadable": func(row *domain.DatabaseInstance) { row.RollbackLog = "{" },
		"another database": func(row *domain.DatabaseInstance) {
			row.RollbackLog = `[{"name":"restore-built-database","ok":true,"forFailure":"other"}]`
		},
		"no copy named before": func(row *domain.DatabaseInstance) { row.FailureReason = RestoreStoppedReason },
	}
	for kind, build := range cutKinds() {
		for name, forget := range lose {
			t.Run(kind+"/"+name, func(t *testing.T) { requireMandatoryAfterForgetting(t, build(t), forget) })
		}
		t.Run(kind+"/original still there", func(t *testing.T) {
			r := build(t)
			row := r.row(t)
			row.Status, row.CurrentStep = string(domain.StatusRestoring), domain.RestoreStepRestoreStopped
			row.FailureReason = fmt.Sprintf(RestoreNotPutBackFormat, "b-1")
			if err := r.world.instances.Update(row); err != nil {
				t.Fatal(err)
			}
			requireRefusedUncopied(t, r, &uncopyable{InPlaceCluster: r.cluster})
		})
	}
}

func requireMandatoryAfterForgetting(t *testing.T, r *cutRestore, forget func(*domain.DatabaseInstance)) {
	t.Helper()
	standing := r.cluster
	r.cluster = &failingReplace{InPlaceCluster: standing, fails: 2, built: asAPIServer(r)}
	failedFirstTime(t, r)
	row := r.row(t)
	forget(row)
	if err := r.world.instances.Update(row); err != nil {
		t.Fatal(err)
	}
	requireRefusedUncopied(t, r, &uncopyable{InPlaceCluster: standing})
}

func requireRefusedUncopied(t *testing.T, r *cutRestore, cluster InPlaceCluster) {
	t.Helper()
	told := &alerts{}
	r.restorer.alerter, r.cluster = told, cluster
	err := r.run()
	var outcome *InPlaceRestoreError
	if !errors.As(err, &outcome) || !strings.HasPrefix(outcome.Public, RestoreUncopied) || len(told.uncopiable) != 1 {
		t.Errorf("answer %v, staff told %d times", err, len(told.uncopiable))
	}
}

// asAPIServer gives every object a new database is made of an identity of its
// own, which the API server does and the mock does not.
func asAPIServer(r *cutRestore) func() {
	built := 0
	return func() {
		if r.mock == nil {
			return
		}
		for _, object := range r.mock.CRDs {
			if object.GetUID() == "" {
				built++
				object.SetUID(types.UID(fmt.Sprintf("built-%d", built)))
			}
		}
	}
}

// The same on a single host, where the database a restore built is a container
// that exits and cannot be started again.
func TestInPlaceRestore_AContainerARestoreBuiltThatCannotStartIsReplaced(t *testing.T) {
	broken := map[string]struct {
		build func(*testing.T) *cutRestore
		exit  func(*cutRestore)
	}{
		"postgres":   {hostPostgresCutRestore(false), exitPostgres},
		"documentdb": {hostPostgresCutRestore(true), exitPostgres},
		"mysql": {hostMySQLCutRestore, func(r *cutRestore) {
			host := mysqlHostOf(r)
			host.hostEngine.containers["excalibase-p1-mysql"] = false
			host.hostEngine.refuseStarts = true
			host.hostEngine.afterRemoveVolume = func() { host.hostEngine.refuseStarts = false }
		}},
	}
	for kind, engine := range broken {
		t.Run(kind, func(t *testing.T) {
			r := engine.build(t)
			standing := r.cluster
			r.cluster = &failingReplace{InPlaceCluster: standing, fails: 2}
			kept := failedFirstTime(t, r)
			r.cluster = standing
			engine.exit(r)
			if err := r.run(); err != nil {
				t.Fatalf("restoring %s: %v", kept, err)
			}
			if row := r.row(t); row.Status != string(domain.StatusActive) {
				t.Errorf("after success: %s %q", row.Status, row.FailureReason)
			}
		})
	}
}

func exitPostgres(r *cutRestore) {
	host := r.cluster.(*DockerBackupAdapter).docker.(*faultyPostgresHost)
	host.running[provisioner.DatabaseContainerName("dk-1")] = false
	for name, id := range host.containers.ids {
		host.running[name], host.running[id] = false, false
	}
	host.cannotStart = true
}

// neverRemoves fails a replace before it touches anything and does not say so.
type neverRemoves struct {
	*uncopyable
}

func (n *neverRemoves) TakeSafetyBackup(ctx context.Context, inst *domain.DatabaseInstance) (string, error) {
	return n.InPlaceCluster.TakeSafetyBackup(ctx, inst)
}

func (n *neverRemoves) ReplaceDatabase(context.Context, *domain.DatabaseInstance, map[string]interface{}) error {
	return errRestoreCut
}

// A failure that left the original there records nothing: it stays a database
// that is only replaced copied.
func TestInPlaceRestore_TheOriginalIsNeverRecordedAsOurs(t *testing.T) {
	for kind, build := range cutKinds() {
		t.Run(kind, func(t *testing.T) {
			r := build(t)
			standing := r.cluster
			row := r.row(t)
			row.Status, row.CurrentStep = string(domain.StatusRestoring), domain.RestoreStepRestoreStopped
			row.FailureReason = fmt.Sprintf(RestoreNotPutBackFormat, "b-1")
			if err := r.world.instances.Update(row); err != nil {
				t.Fatal(err)
			}
			r.cluster = &neverRemoves{&uncopyable{InPlaceCluster: standing}}
			_ = r.run()
			requireRefusedUncopied(t, r, &uncopyable{InPlaceCluster: standing})
		})
	}
}
