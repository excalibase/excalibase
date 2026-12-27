package provisioner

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

// EXC-1244: a plan or disk write that fails is judged by what the cluster holds afterwards.

var errWrite = errors.New("the write timed out")

// failingWrites is a cluster whose writes fail: of the MySQLCluster after taking it or not, and of the
// settings on the call named.
type failingWrites struct {
	*k8s.MockClient
	taken, unreadable            bool
	settingsFail                 map[int]bool
	settingsWrites, clusterReads int
}

func (f *failingWrites) UpdateCRD(ctx context.Context, gvr schema.GroupVersionResource, namespace string, obj *unstructured.Unstructured) error {
	if gvr != k8s.MOCOClusterGVR {
		return f.MockClient.UpdateCRD(ctx, gvr, namespace, obj)
	}
	if f.taken {
		if err := f.MockClient.UpdateCRD(ctx, gvr, namespace, obj); err != nil {
			return err
		}
	}
	if f.unreadable {
		f.clusterReads = -1
	}
	return errWrite
}

func (f *failingWrites) GetCRD(ctx context.Context, gvr schema.GroupVersionResource, namespace, name string) (*unstructured.Unstructured, error) {
	if gvr == k8s.MOCOClusterGVR && f.clusterReads < 0 {
		return nil, errWrite
	}
	return f.MockClient.GetCRD(ctx, gvr, namespace, name)
}

func (f *failingWrites) ApplyCRD(ctx context.Context, gvr schema.GroupVersionResource, namespace string, obj *unstructured.Unstructured) error {
	if gvr == k8s.ConfigMapGVR {
		f.settingsWrites++
		if f.settingsFail[f.settingsWrites] {
			return fmt.Errorf("write %d of the settings: %w", f.settingsWrites, errWrite)
		}
	}
	return f.MockClient.ApplyCRD(ctx, gvr, namespace, obj)
}

// settingsOf is what the cluster's mysqld runs with.
func settingsOf(t *testing.T, mock *k8s.MockClient) string {
	t.Helper()
	named := k8s.MySQLClusterSettingsName(mock.CRDs[mysqlClusterKey])
	cm, ok := mock.CRDs[mysqlTestNS+"/"+named]
	if !ok {
		t.Fatalf("the cluster names settings %q that do not exist", named)
	}
	data, _, _ := unstructured.NestedMap(cm.Object, "data")
	return fmt.Sprint(data)
}

// failingCluster is a cluster made on the Free plan, then given the faults.
func failingCluster(t *testing.T, faults failingWrites) (*MySQLProvisioner, *failingWrites) {
	t.Helper()
	mock, prov := newMySQLTest(t)
	applyTestCluster(t, mock, mysqlFree)
	if err := prov.ApplyPlan(context.Background(), mysqlTestNS, mysqlTestProject, mysqlFree, "5Gi"); err != nil {
		t.Fatal(err)
	}
	faults.MockClient = mock
	return NewMySQLProvisioner(&faults), &faults
}

func TestMySQLSetPlanThatFails(t *testing.T) {
	cases := map[string]struct {
		faults                    failingWrites
		ok, unknown, keptSettings bool
	}{
		"refused":                  {keptSettings: true},
		"taken":                    {faults: failingWrites{taken: true}, ok: true},
		"no answer":                {faults: failingWrites{unreadable: true}, unknown: true, keptSettings: true},
		"the settings write fails": {faults: failingWrites{settingsFail: map[int]bool{1: true}}, keptSettings: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			prov, cluster := failingCluster(t, tc.faults)
			before := settingsOf(t, cluster.MockClient)
			err := prov.SetPlan(context.Background(), mysqlTestNS, mysqlTestProject, mysqlStandard, "50Gi")
			if (err == nil) != tc.ok || errors.Is(err, ErrClusterWriteUnknown) != tc.unknown {
				t.Fatalf("err = %v", err)
			}
			if kept := settingsOf(t, cluster.MockClient) == before; kept != tc.keptSettings {
				t.Errorf("settings kept: %v, want %v", kept, tc.keptSettings)
			}
		})
	}
}

// A database removed from a namespace it shares leaves none of its settings behind.
func TestMySQLRemoveDatabaseRemovesEverySettingsObject(t *testing.T) {
	mock, prov := newMySQLTest(t)
	applyTestCluster(t, mock, mysqlFree)
	if err := prov.SetPlan(context.Background(), mysqlTestNS, mysqlTestProject, mysqlStandard, "50Gi"); err != nil {
		t.Fatal(err)
	}
	if err := prov.RemoveDatabase(context.Background(), mysqlTestNS, mysqlTestProject); err != nil {
		t.Fatal(err)
	}
	base := mysqlTestNS + "/" + k8s.MySQLConfigName(domain.NewInfraNames(mysqlTestProject))
	for key := range mock.CRDs {
		if strings.HasPrefix(key, base) {
			t.Errorf("%s is left", key)
		}
	}
}

func TestMySQLSetDiskWhoseClusterCannotBeReadSendsNothing(t *testing.T) {
	prov, cluster := failingCluster(t, failingWrites{})
	cluster.clusterReads = -1
	err := prov.SetDisk(context.Background(), mysqlTestNS, mysqlTestProject, "60Gi")
	if err == nil || errors.Is(err, ErrClusterWriteUnknown) {
		t.Fatalf("nothing was sent, so nothing is unsure: %v", err)
	}
}
