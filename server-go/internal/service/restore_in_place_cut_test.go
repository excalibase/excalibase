package service

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// EXC-1213: an in-place restore cut at any cluster call must never delete a
// database it has not replaced.

var errRestoreCut = errors.New("connection reset by peer")

const originalUID = "original"

// faults fails the at-th outside call of a restore, or every one from there on.
type faults struct {
	at, seen int
	lasting  bool
	// carried: a removal that fails is carried out all the same.
	carried bool
	hit     string
	// untouched: the original data was still there when the fault hit, and
	// the fault did not carry its removal out.
	untouched bool
	// intact reports whether the original data is there now.
	intact func() bool
}

func (f *faults) fail(call string) error {
	f.seen++
	if f.at != 0 && (f.seen == f.at || (f.lasting && f.seen > f.at)) {
		if f.seen == f.at {
			f.hit = call
			f.untouched = f.intact() && !(f.carried && isRemoval(call))
		}
		return fmt.Errorf("%s: %w", call, errRestoreCut)
	}
	return nil
}

func isRemoval(call string) bool {
	return strings.HasPrefix(call, "Delete") || strings.HasPrefix(call, "Remove")
}

// cutOnCall is a cluster whose calls fail.
type cutOnCall struct {
	*k8s.MockClient
	*faults
}

func (c *cutOnCall) GetCRD(ctx context.Context, gvr schema.GroupVersionResource, ns, name string) (*unstructured.Unstructured, error) {
	if err := c.fail("GetCRD " + name); err != nil {
		return nil, err
	}
	return c.MockClient.GetCRD(ctx, gvr, ns, name)
}

func (c *cutOnCall) CRDExists(ctx context.Context, gvr schema.GroupVersionResource, ns, name string) (bool, error) {
	if err := c.fail("CRDExists " + name); err != nil {
		return false, err
	}
	return c.MockClient.CRDExists(ctx, gvr, ns, name)
}

func (c *cutOnCall) DeleteCRD(ctx context.Context, gvr schema.GroupVersionResource, ns, name string) error {
	if err := c.fail("DeleteCRD " + name); err != nil {
		if c.carried {
			_ = c.MockClient.DeleteCRD(ctx, gvr, ns, name)
		}
		return err
	}
	return c.MockClient.DeleteCRD(ctx, gvr, ns, name)
}

func (c *cutOnCall) DeleteCRDUnchanged(ctx context.Context, gvr schema.GroupVersionResource, ns string, o *unstructured.Unstructured) error {
	if err := c.fail("DeleteCRD " + o.GetName()); err != nil {
		if c.carried {
			_ = c.MockClient.DeleteCRD(ctx, gvr, ns, o.GetName())
		}
		return err
	}
	return c.MockClient.DeleteCRDUnchanged(ctx, gvr, ns, o)
}

func (c *cutOnCall) ApplyCRD(ctx context.Context, gvr schema.GroupVersionResource, ns string, obj *unstructured.Unstructured) error {
	if err := c.fail("ApplyCRD " + obj.GetKind()); err != nil {
		return err
	}
	return c.MockClient.ApplyCRD(ctx, gvr, ns, obj)
}

func (c *cutOnCall) GetSecret(ctx context.Context, ns, name string) (map[string][]byte, error) {
	if err := c.fail("GetSecret " + name); err != nil {
		return nil, err
	}
	return c.MockClient.GetSecret(ctx, ns, name)
}

func (c *cutOnCall) CreateSecret(ctx context.Context, ns, name string, data map[string][]byte) error {
	if err := c.fail("CreateSecret " + name); err != nil {
		return err
	}
	return c.MockClient.CreateSecret(ctx, ns, name, data)
}

func (c *cutOnCall) DeleteSecret(ctx context.Context, ns, name string) error {
	if err := c.fail("DeleteSecret " + name); err != nil {
		return err
	}
	return c.MockClient.DeleteSecret(ctx, ns, name)
}

func (c *cutOnCall) KeepSecretsPastOwner(ctx context.Context, ns string, names []string) error {
	if err := c.fail("KeepSecretsPastOwner"); err != nil {
		return err
	}
	return c.MockClient.KeepSecretsPastOwner(ctx, ns, names)
}

func (c *cutOnCall) ListPVCs(ctx context.Context, ns string) ([]string, error) {
	if err := c.fail("ListPVCs"); err != nil {
		return nil, err
	}
	return c.MockClient.ListPVCs(ctx, ns)
}

// cutRestore is one project with its real adapter over a world that fails.
type cutRestore struct {
	*faults
	// present reports whether the project has a database at all.
	present  func() bool
	cluster  InPlaceCluster
	restorer *InPlaceRestore
	world    *inPlaceWorld
	request  domain.RestoreRequest
	// the cluster kinds' own objects; nil on a single host.
	mock *k8s.MockClient
	key  string
}

func clusterCutRestore(kube *cutOnCall, mock *k8s.MockClient, key string) *cutRestore {
	mock.CRDs[key].SetUID(originalUID)
	kube.intact = func() bool { return mock.CRDs[key] != nil && mock.CRDs[key].GetUID() == originalUID }
	return &cutRestore{faults: kube.faults, mock: mock, key: key, present: func() bool { return mock.CRDs[key] != nil }}
}

func postgresCutRestore(documentDB bool) func(*testing.T) *cutRestore {
	return func(t *testing.T) *cutRestore {
		t.Helper()
		adapter, mock := inPlaceAdapter(t, "completed")
		source := backedUpSource()
		source.Status, source.DocumentDB = string(domain.StatusActive), documentDB
		kube := &cutOnCall{MockClient: mock, faults: &faults{}}
		adapter.k8sClient = kube
		r := clusterCutRestore(kube, mock, srcCluster)
		r.world, r.restorer = newInPlaceWorld(t, source)
		r.cluster, r.request = adapter, restoreAt()
		r.request.TargetProjectID = source.ProjectID
		return r
	}
}

func mysqlCutRestore(t *testing.T) *cutRestore {
	t.Helper()
	lab := newMySQLAdapterLab(t, sourceKeys()...)
	lab.liveSourceCluster(t)
	lab.cronJob()
	lab.adapter.SetReadyPoller(lab.everyRunItsOwn())
	lab.adapter.SetPodStreamer(&fakeMOCOPods{clock: &lab.now, gtid: serverA + ":1-1", source: serverB})
	source := *lab.source
	source.Status, source.BackupEnabled = string(domain.StatusActive), boolPtr(true)
	kube := &cutOnCall{MockClient: lab.mock, faults: &faults{}}
	lab.adapter.kube = kube
	open := lab.adapter.openStore
	lab.adapter.openStore = func(ctx context.Context, store *domain.S3Credentials) (ObjectDeleter, error) {
		if err := kube.fail("OpenStore"); err != nil {
			return nil, err
		}
		return open(ctx, store)
	}
	r := clusterCutRestore(kube, lab.mock, sourceClusterKey)
	r.world, r.restorer = newInPlaceWorld(t, &source)
	r.cluster, r.request = lab.adapter, restoreAt()
	r.request.TargetProjectID, r.request.TargetTime = source.ProjectID, zoned(at(7, 30))
	return r
}

// run waits for the backup a restore starts beside its answer: its calls are cut like the others.
func (r *cutRestore) run() error {
	err := r.restorer.Restore(context.Background(), r.cluster, r.request.TargetProjectID, r.request)
	r.restorer.newBackups.Wait()
	return err
}

func (r *cutRestore) row(t *testing.T) *domain.DatabaseInstance {
	t.Helper()
	row, err := r.world.instances.FindByProjectID(r.request.TargetProjectID)
	if err != nil || row == nil {
		t.Fatalf("row: %v", err)
	}
	return row
}

// check holds the two promises: data a fault did not remove stays and stays
// in service, and a removed database can always be rebuilt by restoring again.
func (r *cutRestore) check(t *testing.T, err error) {
	t.Helper()
	hit, lasting := r.hit, r.lasting
	r.at = 0
	row := r.row(t)
	if err != nil && r.untouched && !r.intact() {
		t.Errorf("cut at %s (%v): removed a healthy database", hit, err)
		return
	}
	if r.intact() {
		// With the cluster unreachable for good the project may stop, saying so.
		stopped := lasting && row.CurrentStep == domain.RestoreStepRestoreStopped
		if row.Status != string(domain.StatusActive) && !stopped {
			t.Errorf("cut at %s: data untouched, project %s (%q)", hit, row.Status, row.FailureReason)
		}
		return
	}
	if row.Status == string(domain.StatusActive) && r.present() {
		return
	}
	if again := r.run(); again != nil {
		t.Errorf("cut at %s (%v): restoring again fails: %v", hit, err, again)
		return
	}
	if row := r.row(t); row.Status != string(domain.StatusActive) || !r.present() {
		t.Errorf("cut at %s: after restoring again the project is %s, database %v", hit, row.Status, r.present())
	}
}

func cutKinds() map[string]func(*testing.T) *cutRestore {
	return map[string]func(*testing.T) *cutRestore{
		"postgres": postgresCutRestore(false), "documentdb": postgresCutRestore(true), "mysql": mysqlCutRestore,
		"single-host postgres": hostPostgresCutRestore(false), "single-host documentdb": hostPostgresCutRestore(true),
		"single-host mysql": hostMySQLCutRestore,
	}
}

func TestInPlaceRestore_CutAnywhereNeverRemovesAHealthyDatabase(t *testing.T) {
	variants := map[string]faults{"once": {}, "unreachable": {lasting: true}, "removal-carried-out": {carried: true}}
	for kind, build := range cutKinds() {
		for name, variant := range variants {
			t.Run(kind+"/"+name, func(t *testing.T) {
				control := build(t)
				if err := control.run(); err != nil || control.intact() {
					t.Fatalf("control: %v", err)
				}
				for n := 1; n <= control.seen; n++ {
					r := build(t)
					r.at, r.lasting, r.carried = n, variant.lasting, variant.carried
					r.check(t, r.run())
				}
			})
		}
	}
}

// Each adapter alone says so when it fails before it removed anything, so
// that no rollback has to find that out.
func TestInPlaceRestore_AFailureBeforeTheRemovalIsMarked(t *testing.T) {
	for kind, build := range cutKinds() {
		t.Run(kind, func(t *testing.T) {
			control, err := replaceCutAt(t, build, 0)
			if err != nil {
				t.Fatalf("control: %v", err)
			}
			for n := 1; n <= control.seen; n++ {
				r, err := replaceCutAt(t, build, n)
				if err != nil && r.untouched && !errors.Is(err, ErrDatabaseNotReplaced) && !errors.Is(err, ErrDatabaseUnverified) {
					t.Errorf("cut at %s: not marked: %v", r.hit, err)
				}
			}
		})
	}
}

// replaceCutAt runs the adapter's replace alone, with the n-th call failing.
func replaceCutAt(t *testing.T, build func(*testing.T) *cutRestore, n int) (*cutRestore, error) {
	t.Helper()
	r := build(t)
	inst := r.row(t)
	target, err := r.cluster.InPlaceRecoveryTarget(context.Background(), inst, r.request)
	if err != nil {
		t.Fatalf("target: %v", err)
	}
	r.seen, r.at = 0, n
	return r, r.cluster.ReplaceDatabase(context.Background(), inst, target)
}

// The delete call failing before it reached the cluster is "nothing changed",
// said in those words.
func TestInPlaceRestore_AFailedDeleteSaysNothingWasChanged(t *testing.T) {
	for kind, build := range map[string]func(*testing.T) *cutRestore{"postgres": postgresCutRestore(false), "mysql": mysqlCutRestore} {
		t.Run(kind, func(t *testing.T) {
			r := build(t)
			r.mock.DeleteCRDError = errRestoreCut
			var outcome *InPlaceRestoreError
			if err := r.run(); !errors.As(err, &outcome) || outcome.Public != RestoreNotStarted {
				t.Fatalf("got %v", err)
			}
			if !r.intact() {
				t.Fatal("the database was deleted")
			}
		})
	}
}

// The second lock: whatever error a replace reports, the rollback deletes
// nothing while the database it started with is still there.
type silentReplace struct{ *K8sBackupAdapter }

func (silentReplace) ReplaceDatabase(context.Context, *domain.DatabaseInstance, map[string]interface{}) error {
	return errors.New("an error that does not say whether anything changed")
}

func TestInPlaceRestore_TheRollbackItselfRefusesToDeleteAnUnreplacedDatabase(t *testing.T) {
	r := postgresCutRestore(false)(t)
	adapter := r.cluster.(*K8sBackupAdapter)
	calls := 0
	r.cluster = &countingReplace{silentReplace: silentReplace{adapter}, calls: &calls}
	var outcome *InPlaceRestoreError
	if err := r.run(); !errors.As(err, &outcome) || outcome.Public != RestoreNotStarted {
		t.Fatalf("got %v", err)
	}
	if calls != 1 {
		t.Errorf("replace ran %d times; the rollback must not replace an unreplaced database", calls)
	}
	if row := r.row(t); row.Status != string(domain.StatusActive) || !r.intact() {
		t.Errorf("project %s, original stands %v", row.Status, r.intact())
	}
}

type countingReplace struct {
	silentReplace
	calls *int
}

func (c *countingReplace) ReplaceDatabase(ctx context.Context, inst *domain.DatabaseInstance, target map[string]interface{}) error {
	*c.calls++
	return c.silentReplace.ReplaceDatabase(ctx, inst, target)
}

// A definition saved by a replace that never deleted anything is stale: the
// next restore reads the running cluster again.
func TestInPlaceRestore_ADefinitionSavedBeforeANoopIsNotReused(t *testing.T) {
	r := postgresCutRestore(false)(t)
	r.mock.DeleteCRDError = errRestoreCut
	_ = r.run()
	r.mock.DeleteCRDError = nil
	_ = unstructured.SetNestedField(r.mock.CRDs[r.key].Object, "900Gi", "spec", "storage", "size")
	if err := r.run(); err != nil {
		t.Fatal(err)
	}
	if size, _, _ := unstructured.NestedString(r.mock.CRDs[r.key].Object, "spec", "storage", "size"); size != "900Gi" {
		t.Errorf("rebuilt with the stale size %s", size)
	}
}

// everyRunItsOwn is mocoPoller for a test that takes more than one manual
// backup: each Job writes a run of its own.
func (lab *mysqlAdapterLab) everyRunItsOwn() provisioner.Poller {
	now, taken := time.Unix(0, 0), 0
	return provisioner.Poller{
		Interval: time.Second, Timeout: time.Minute,
		Now: func() time.Time { return now },
		After: func(d time.Duration) <-chan time.Time {
			now = now.Add(d)
			for key, job := range lab.mock.CRDs {
				done, _, _ := unstructured.NestedInt64(job.Object, "status", "succeeded")
				if job.GetKind() != "Job" || !strings.Contains(key, "-manual-") || done > 0 {
					continue
				}
				taken++
				run := at(13, 0).Add(time.Duration(taken-1) * 10 * time.Minute)
				_ = unstructured.SetNestedField(job.Object, int64(1), "status", "succeeded")
				_ = unstructured.SetNestedField(job.Object, run.Add(-30*time.Second).Format(time.RFC3339), "status", "startTime")
				_ = unstructured.SetNestedField(job.Object, run.Add(2*time.Minute).Format(time.RFC3339), "status", "completionTime")
				lab.objects.keys = append(lab.objects.keys, k8s.MOCOBackupPrefix(mysqlSourceNS, domain.NewInfraNames(mysqlSourceProject))+
					run.Format("20060102-150405")+"/dump.tar")
				sort.Strings(lab.objects.keys)
			}
			tick := make(chan time.Time, 1)
			tick <- now
			return tick
		},
	}
}
