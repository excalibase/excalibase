package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/dbscript"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// halfScripts is a pod whose shell got half of each script: it exits 0 and prints nothing.
type halfScripts struct{ *k8s.MockClient }

func (h halfScripts) ExecInPodStdin(context.Context, string, string, string, []string, string) (string, error) {
	return "", nil
}

func cutScripts(t *testing.T) (*rotationHarness, *domain.DatabaseInstance) {
	t.Helper()
	h := newRotationHarness(t)
	h.clusterWithReplicas()
	h.svc.k8sClient = halfScripts{h.kube}
	inst, err := h.store.FindByProjectID(rotProject)
	if err != nil {
		t.Fatal(err)
	}
	return h, inst
}

func TestAHalfScriptOnAReplicaLeavesTheSessionEndQueued(t *testing.T) {
	h, inst := cutScripts(t)
	queue := &pendingEnds{InstanceStore: h.store}
	row := storage.PendingSessionEnd{ProjectID: rotProject, Pod: rotProject + "-postgres-2", Roles: []string{rotOwner},
		Position: rotPrimaryLSN, ResetAt: time.Now()}
	if err := queue.SavePendingSessionEnd(context.Background(), row); err != nil {
		t.Fatal(err)
	}
	pods := []string{rotPrimary, row.Pod}
	err := h.svc.endLateCopy(context.Background(), queue, inst, row, rotPrimary, pods, pods)
	left, listErr := queue.PendingSessionEnds(context.Background(), rotProject)
	if !errors.Is(err, dbscript.ErrUnfinished) || listErr != nil || len(left) != 1 {
		t.Fatalf("err %v, queued %d (%v), want the retry kept", err, len(left), listErr)
	}
}

func TestAHalfScriptOnSuperuserSQLIsAnError(t *testing.T) {
	h, inst := cutScripts(t)
	if err := h.svc.execAsSuperuser(context.Background(), inst, "", closeCarriedRolesSQL); !errors.Is(err, dbscript.ErrUnfinished) {
		t.Fatalf("closing the carried logins: %v", err)
	}
	if err := h.svc.execMongoUserSQL(context.Background(), inst, rotPrimary, dropMongoUserSQL("someone")); !errors.Is(err, dbscript.ErrUnfinished) {
		t.Fatalf("removing a DocumentDB user: %v", err)
	}
}

func TestAHalfScriptNeverMarksTheDiskGuardsWorkDone(t *testing.T) {
	lab := newGuardLab(t)
	lab.guard.projects.k8sClient = halfScripts{lab.mock}
	inst, err := lab.svc.store.FindByProjectID(testOpsDB)
	if err != nil {
		t.Fatal(err)
	}
	cluster := opsCluster(t, lab.mock)
	if _, err := lab.guard.hold(context.Background(), inst, k8s.DiskReadOnly{}); !errors.Is(err, dbscript.ErrUnfinished) {
		t.Errorf("hold: %v", err)
	}
	if err := lab.guard.endWriters(context.Background(), inst, k8s.DiskReadOnly{}); !errors.Is(err, dbscript.ErrUnfinished) {
		t.Errorf("ending the writers: %v", err)
	}
	lab.guard.seen[inst.ProjectID] = &guardSeen{}
	if err := lab.guard.keepLoginsWritable(context.Background(), inst, cluster); !errors.Is(err, dbscript.ErrUnfinished) {
		t.Errorf("keeping the platform's logins writable: %v", err)
	}
}

// ranToTheEnd is a test double's answer to a script that ran: its end marker comes last.
func ranToTheEnd(stdin, out string, err error) (string, error) {
	if err == nil && strings.Contains(stdin, dbscript.Done) {
		out += dbscript.Done + "\n"
	}
	return out, err
}
