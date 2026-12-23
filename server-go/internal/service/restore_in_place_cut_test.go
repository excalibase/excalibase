package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// EXC-1213: an in-place restore cut at any cluster call must never delete a
// database it has not replaced.

var errClusterCut = errors.New("connection reset by peer")

const originalUID = "original"

// cutOnCall fails the at-th cluster call, or every one from there on.
type cutOnCall struct {
	*k8s.MockClient
	at, seen int
	lasting  bool
	// carried: a delete that fails is carried out all the same.
	carried bool
	hit     string
	key     string
	// untouched: the original database was still there when the fault hit,
	// and the fault did not carry a delete out.
	untouched bool
}

func (c *cutOnCall) fail(call string) error {
	c.seen++
	if c.at != 0 && (c.seen == c.at || (c.lasting && c.seen > c.at)) {
		if c.seen == c.at {
			c.hit = call
			original := c.CRDs[c.key]
			c.untouched = original != nil && original.GetUID() == originalUID &&
				!(c.carried && strings.HasPrefix(call, "DeleteCRD"))
		}
		return fmt.Errorf("%s: %w", call, errClusterCut)
	}
	return nil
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

// cutRestore is one project with its real adapter over a cluster that fails.
type cutRestore struct {
	kube     *cutOnCall
	cluster  InPlaceCluster
	restorer *InPlaceRestore
	world    *inPlaceWorld
	request  domain.RestoreRequest
	key      string // the database cluster's object in the mock
}

func postgresCutRestore(documentDB bool) func(*testing.T) *cutRestore {
	return func(t *testing.T) *cutRestore {
		t.Helper()
		adapter, mock := inPlaceAdapter(t, "completed")
		source := backedUpSource()
		source.Status, source.DocumentDB = string(domain.StatusActive), documentDB
		kube := &cutOnCall{MockClient: mock, key: srcCluster}
		adapter.k8sClient = kube
		mock.CRDs[srcCluster].SetUID(originalUID)
		world, restorer := newInPlaceWorld(t, source)
		request := restoreAt()
		request.TargetProjectID = source.ProjectID
		return &cutRestore{kube: kube, cluster: adapter, restorer: restorer, world: world, request: request, key: srcCluster}
	}
}

func mysqlCutRestore(t *testing.T) *cutRestore {
	t.Helper()
	lab := newMySQLAdapterLab(t, sourceKeys()...)
	lab.liveSourceCluster(t)
	lab.cronJob()
	lab.adapter.SetReadyPoller(lab.mocoPoller(k8s.MySQLJobSucceeded))
	source := *lab.source
	source.Status, source.BackupEnabled = string(domain.StatusActive), boolPtr(true)
	kube := &cutOnCall{MockClient: lab.mock, key: sourceClusterKey}
	lab.adapter.kube = kube
	lab.mock.CRDs[sourceClusterKey].SetUID(originalUID)
	world, restorer := newInPlaceWorld(t, &source)
	request := restoreAt()
	request.TargetProjectID, request.TargetTime = source.ProjectID, zoned(at(7, 30))
	return &cutRestore{kube: kube, cluster: lab.adapter, restorer: restorer, world: world, request: request, key: sourceClusterKey}
}

func (r *cutRestore) run() error {
	return r.restorer.Restore(context.Background(), r.cluster, r.request.TargetProjectID, r.request)
}

func (r *cutRestore) row(t *testing.T) *domain.DatabaseInstance {
	t.Helper()
	row, err := r.world.instances.FindByProjectID(r.request.TargetProjectID)
	if err != nil || row == nil {
		t.Fatalf("row: %v", err)
	}
	return row
}

func (r *cutRestore) originalStands() bool {
	cluster := r.kube.CRDs[r.key]
	return cluster != nil && cluster.GetUID() == originalUID
}

// check holds the two promises: an untouched database stays in service, and a
// deleted one can always be rebuilt by restoring again.
func (r *cutRestore) check(t *testing.T, err error) {
	t.Helper()
	at := r.kube.hit
	r.kube.at = 0
	row := r.row(t)
	if err != nil && r.kube.untouched && !r.originalStands() {
		t.Errorf("cut at %s (%v): deleted a database that had not been replaced", at, err)
		return
	}
	if r.originalStands() {
		if row.Status != string(domain.StatusActive) {
			t.Errorf("cut at %s: database untouched, project %s (%q)", at, row.Status, row.FailureReason)
		}
		return
	}
	if row.Status == string(domain.StatusActive) && r.kube.CRDs[r.key] != nil {
		return
	}
	if again := r.run(); again != nil {
		t.Errorf("cut at %s (%v): restoring again fails: %v", at, err, again)
		return
	}
	if row := r.row(t); row.Status != string(domain.StatusActive) || r.kube.CRDs[r.key] == nil {
		t.Errorf("cut at %s: after restoring again the project is %s, database %v", at, row.Status, r.kube.CRDs[r.key] != nil)
	}
}

func TestInPlaceRestore_CutAnywhereNeverDeletesAnUnreplacedDatabase(t *testing.T) {
	kinds := map[string]func(*testing.T) *cutRestore{
		"postgres": postgresCutRestore(false), "documentdb": postgresCutRestore(true), "mysql": mysqlCutRestore,
	}
	faults := map[string]cutOnCall{"once": {}, "unreachable": {lasting: true}, "delete-carried-out": {carried: true}}
	for kind, build := range kinds {
		for name, fault := range faults {
			t.Run(kind+"/"+name, func(t *testing.T) {
				control := build(t)
				if err := control.run(); err != nil || control.originalStands() {
					t.Fatalf("control: %v", err)
				}
				for n := 1; n <= control.kube.seen; n++ {
					r := build(t)
					r.kube.at, r.kube.lasting, r.kube.carried = n, fault.lasting, fault.carried
					r.check(t, r.run())
				}
			})
		}
	}
}

// The delete call failing before it reached the cluster is "nothing changed",
// said in those words.
func TestInPlaceRestore_AFailedDeleteSaysNothingWasChanged(t *testing.T) {
	for kind, build := range map[string]func(*testing.T) *cutRestore{"postgres": postgresCutRestore(false), "mysql": mysqlCutRestore} {
		t.Run(kind, func(t *testing.T) {
			r := build(t)
			r.kube.DeleteCRDError = errClusterCut
			var outcome *InPlaceRestoreError
			if err := r.run(); !errors.As(err, &outcome) || outcome.Public != RestoreNotStarted {
				t.Fatalf("got %v", err)
			}
			if !r.originalStands() {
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
	if row := r.row(t); row.Status != string(domain.StatusActive) || !r.originalStands() {
		t.Errorf("project %s, original stands %v", row.Status, r.originalStands())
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
	r.kube.DeleteCRDError = errClusterCut
	_ = r.run()
	r.kube.DeleteCRDError = nil
	_ = unstructured.SetNestedField(r.kube.CRDs[r.key].Object, "900Gi", "spec", "storage", "size")
	if err := r.run(); err != nil {
		t.Fatal(err)
	}
	if size, _, _ := unstructured.NestedString(r.kube.CRDs[r.key].Object, "spec", "storage", "size"); size != "900Gi" {
		t.Errorf("rebuilt with the stale size %s", size)
	}
}
