package service

import (
	"context"
	"errors"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	storedMoment  = "2026-10-11T12:13:14.123456Z"
	storedCluster = "ns-stored/db-cluster-postgres"
	storedNightly = "ns-stored/db-cluster-postgres-backup"
)

// storedNamesPause is a pause service over the real Postgres provisioner and one running database whose cluster
// carries its stored name, not its project id.
func storedNamesPause(t *testing.T, documentDB bool, cluster string) (*PauseService, *k8s.MockClient, *domain.DatabaseInstance) {
	t.Helper()
	mock := k8s.NewMockClient()
	mock.CRDs["ns-stored/"+cluster+"-postgres"] = &unstructured.Unstructured{Object: map[string]interface{}{
		"metadata": map[string]interface{}{"name": cluster + "-postgres", "namespace": "ns-stored"},
		"spec":     map[string]interface{}{"instances": int64(1)},
		"status":   map[string]interface{}{"currentPrimary": cluster + "-postgres-1", "readyInstances": int64(1)},
	}}
	nightly, err := k8s.BuildScheduledBackup(domain.NewInfraNames(cluster), "ns-stored", "0 3 * * *")
	if err != nil {
		t.Fatal(err)
	}
	mock.CRDs["ns-stored/"+nightly.GetName()] = nightly
	mock.ExecAnswerInPod = func(pod string, _ []string) (string, error) {
		if pod != cluster+"-postgres-1" {
			return "", errors.New("no such pod " + pod)
		}
		return storedMoment + "\n1\n0/1\n", nil
	}
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	inst := &domain.DatabaseInstance{ProjectID: "proj-stored", OrgID: "o", Status: "ACTIVE", DeploymentMode: domain.ModeK8s,
		Tier: domain.Free, Namespace: "ns-stored", DocumentDB: documentDB,
		Infra: domain.InfraNames{ClusterName: cluster, VaultKey: "db-vault", CDCKey: "db-cdc", BackupPrefix: "db-backup", SecretPrefix: "db-secret", HostLabel: "db-host"}}
	if err := store.Create(inst); err != nil {
		t.Fatal(err)
	}
	svc := NewPauseService(PauseServiceConfig{Instances: store, Backups: &fakeBackupTrigger{},
		Pausers: map[domain.DeploymentMode]provisioner.Pauser{domain.ModeK8s: provisioner.NewPostgreSQLProvisioner(mock, "")}})
	return svc, mock, inst
}

func noteOf(mock *k8s.MockClient, key string) (string, string) {
	annotations := mock.CRDs[key].GetAnnotations()
	return annotations["cnpg.io/hibernation"], annotations["excalibase.io/last-restorable"]
}

func nightlyOff(mock *k8s.MockClient, key string) bool {
	off, _, _ := unstructured.NestedBool(mock.CRDs[key].Object, "spec", "suspend")
	return off
}

func TestAPauseAndAResumeUseTheStoredName(t *testing.T) {
	for name, documentDB := range map[string]bool{"Postgres": false, "DocumentDB": true} {
		t.Run(name, func(t *testing.T) {
			svc, mock, inst := storedNamesPause(t, documentDB, "db-cluster")
			if err := svc.Pause(context.Background(), inst.ProjectID, domain.PauseReasonManual); err != nil {
				t.Fatal(err)
			}
			if asleep, note := noteOf(mock, storedCluster); asleep != "on" || note != storedMoment || !nightlyOff(mock, storedNightly) {
				t.Errorf("paused: hibernation %q, note %q, nightly off %v", asleep, note, nightlyOff(mock, storedNightly))
			}
			if err := svc.Resume(context.Background(), inst.ProjectID); err != nil {
				t.Fatal(err)
			}
			if asleep, note := noteOf(mock, storedCluster); asleep != "off" || note != "" || nightlyOff(mock, storedNightly) {
				t.Errorf("resumed: hibernation %q, note %q, nightly off %v", asleep, note, nightlyOff(mock, storedNightly))
			}
		})
	}
}

// The start of a stopped database for its last dump is the third way into the pauser.
func TestAStartForADumpUsesTheStoredName(t *testing.T) {
	svc, mock, inst := storedNamesPause(t, false, "db-cluster")
	mock.CRDs[storedCluster].SetAnnotations(map[string]string{"cnpg.io/hibernation": "on", "excalibase.io/last-restorable": storedMoment})
	if err := svc.StartForBackup(context.Background(), inst); err != nil {
		t.Fatal(err)
	}
	if asleep, note := noteOf(mock, storedCluster); asleep != "off" || note != "" {
		t.Errorf("hibernation %q, note %q", asleep, note)
	}
}

// A neighbour that carries the project id as its name is never touched in place of the stored one.
func TestAPauseLeavesAClusterNamedAfterTheProjectAlone(t *testing.T) {
	svc, mock, inst := storedNamesPause(t, false, "db-cluster")
	other := mock.CRDs[storedCluster].DeepCopy()
	other.SetName("proj-stored-postgres")
	mock.CRDs["ns-stored/proj-stored-postgres"] = other
	if err := svc.Pause(context.Background(), inst.ProjectID, domain.PauseReasonManual); err != nil {
		t.Fatal(err)
	}
	if asleep, _ := noteOf(mock, "ns-stored/proj-stored-postgres"); asleep != "" {
		t.Error("the wrong cluster was paused")
	}
}

// Every database of today is named after its project id.
func TestAPauseOfADatabaseNamedAfterItsProjectIsAsBefore(t *testing.T) {
	svc, mock, inst := storedNamesPause(t, true, "proj-stored")
	if err := svc.Pause(context.Background(), inst.ProjectID, domain.PauseReasonManual); err != nil {
		t.Fatal(err)
	}
	if asleep, note := noteOf(mock, "ns-stored/proj-stored-postgres"); asleep != "on" || note != storedMoment {
		t.Errorf("hibernation %q, note %q", asleep, note)
	}
}

// namedCalls notes the name every step of the pauser is given.
type namedCalls struct {
	stopped bool
	given   map[string]string
}

func (p *namedCalls) StopReplication(_ context.Context, _, name string) error {
	p.given["replication"] = name
	return nil
}
func (p *namedCalls) Pause(_ context.Context, _, name string) error {
	p.given["pause"] = name
	return nil
}
func (p *namedCalls) Resume(_ context.Context, _, name string) error {
	p.given["resume"] = name
	return nil
}
func (p *namedCalls) WorkloadStopped(_ context.Context, _, name string) (bool, error) {
	p.given["stopped"] = name
	return p.stopped, nil
}

// Every call into a pauser, for every engine and host, carries the stored cluster name.
func TestEveryCallOfThePauserCarriesTheStoredName(t *testing.T) {
	inst := &domain.DatabaseInstance{}
	svc, _, _, _ := setupPauseTest(t)
	for name, call := range map[string]func(p *namedCalls) error{
		"stopServing":  func(p *namedCalls) error { _, err := svc.stopServing(context.Background(), p, inst); return err },
		"runResume":    func(p *namedCalls) error { _, err := svc.runResume(context.Background(), p, inst); return err },
		"resumable":    func(p *namedCalls) error { _, err := svc.resumable(context.Background(), p, inst); return err },
		"mayBeStopped": func(p *namedCalls) error { svc.mayBeStopped(p, inst); return nil },
		"StartForBackup": func(p *namedCalls) error {
			return pauseServiceOf(map[domain.DeploymentMode]provisioner.Pauser{"": p}, nil).StartForBackup(context.Background(), inst)
		},
	} {
		// Each call gets its own row: a stop that was asked for is noted on it.
		*inst = domain.DatabaseInstance{ProjectID: "proj-stored", Namespace: "ns-stored", Status: string(domain.StatusPausing),
			Infra: domain.InfraNames{ClusterName: "db-cluster"}}
		p := &namedCalls{stopped: true, given: map[string]string{}}
		err := call(p)
		if len(p.given) == 0 {
			t.Errorf("%s asked nothing: %v", name, err)
		}
		for step, given := range p.given {
			if given != "db-cluster" {
				t.Errorf("%s: %s was given %q", name, step, given)
			}
		}
	}
}

// A write that is refused leaves the database running with its nightly backup, and the next try pauses it.
func TestAPauseRefusedHalfwayGivesTheNightlyBackupBack(t *testing.T) {
	_, mock, inst := storedNamesPause(t, false, "db-cluster")
	prov := provisioner.NewPostgreSQLProvisioner(mock, "")
	refusing := &refusesCluster{MockClient: mock, left: 1}
	first := provisioner.NewPostgreSQLProvisioner(refusing, "")
	if err := first.Pause(context.Background(), inst.Namespace, inst.Infra.ClusterName); err == nil {
		t.Fatal("the refused write was reported as a pause")
	}
	if asleep, note := noteOf(mock, storedCluster); asleep != "" || note != "" || nightlyOff(mock, storedNightly) {
		t.Errorf("after the refusal: hibernation %q, note %q, nightly off %v", asleep, note, nightlyOff(mock, storedNightly))
	}
	if err := prov.Pause(context.Background(), inst.Namespace, inst.Infra.ClusterName); err != nil {
		t.Fatal(err)
	}
	if asleep, note := noteOf(mock, storedCluster); asleep != "on" || note != storedMoment || !nightlyOff(mock, storedNightly) {
		t.Errorf("the next try: hibernation %q, note %q", asleep, note)
	}
}

type refusesCluster struct {
	*k8s.MockClient
	left int
}

// GetCRD hands out a copy, as the API server does.
func (c *refusesCluster) GetCRD(ctx context.Context, gvr schema.GroupVersionResource, namespace, name string) (*unstructured.Unstructured, error) {
	obj, err := c.MockClient.GetCRD(ctx, gvr, namespace, name)
	return obj.DeepCopy(), err
}

func (c *refusesCluster) UpdateCRD(ctx context.Context, gvr schema.GroupVersionResource, namespace string, obj *unstructured.Unstructured) error {
	if gvr == k8s.CNPGClusterGVR && c.left > 0 {
		c.left--
		return errors.New("forbidden")
	}
	return c.MockClient.UpdateCRD(ctx, gvr, namespace, obj)
}
