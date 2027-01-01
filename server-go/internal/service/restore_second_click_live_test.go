//go:build live

package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// The server that runs a restore into the same project stops while the operator fills the new database. The customer's next
// click must go through with the backup chosen, and must not read that nothing was changed: the old database is gone.
//
// Run with: go test ./internal/service/ -tags=live -run TestLiveTheSecondClickAfterAStoppedRestoreGoesThrough -v -count=1 -timeout 90m
func TestLiveTheSecondClickAfterAStoppedRestoreGoesThrough(t *testing.T) {
	lab := &backupLab{documentDBLab: startDocumentDBLab(t), suffix: randomHex(t, 3)}
	lab.sourceID = "second" + lab.suffix
	lab.installBackupStack(t)
	lab.provisionSource(t)
	world, restorer := newInPlaceWorld(t, lab.source)
	lab.adapter.SetInstanceStore(world.instances)
	// How long a click waits for its copy; 15 minutes in production.
	lab.adapter.SetRestoreReadyTimeout(5 * time.Minute)
	lab.write(t, lab.sourceID, 1, 1000)
	asked := lab.takeBackup(t)
	s := &secondClick{lab: lab, world: world, restorer: restorer, want: lab.checksums(t, lab.sourceID), asked: asked}

	// The filling ends by itself a little later.
	t.Run("the new database is being filled", func(t *testing.T) {
		s.run(t, domain.RestoreRequest{BackupID: asked})
	})
	if row := s.row(t); row.Status != string(domain.StatusActive) {
		t.Fatalf("the project is not back, so the second case cannot be run: %s %q", row.Status, row.FailureReason)
	}
	// The filling never ends: the point asked for is not in the archive.
	t.Run("the new database never gets ready", func(t *testing.T) {
		s.run(t, domain.RestoreRequest{BackupID: asked, TargetName: "no-such-point"})
	})
}

// secondClick is a project whose restore lost its server, and the clicks that follow.
type secondClick struct {
	lab      *backupLab
	world    *inPlaceWorld
	restorer *InPlaceRestore
	want     string
	asked    string
}

func (s *secondClick) run(t *testing.T, first domain.RestoreRequest) {
	lab := s.lab
	lab.write(t, lab.sourceID, 100001, 100100)
	s.stopWhileFilling(t, first)
	stopped := time.Now()
	say := func(when string) {
		row := s.row(t)
		pods, _ := lab.kubectlOutput("get", "pods", "-n", lab.source.Namespace, "--no-headers")
		t.Logf("[%4.0f s after the stop] %s\n  project: %s / %s / %q\n  over the network: %s\n  pods:\n%s", time.Since(stopped).Seconds(), when,
			row.Status, row.CurrentStep, row.FailureReason, s.overTheNetwork(), pods)
	}
	say("nobody has looked yet")

	pass := recoveryOf(s.world, s.world)
	pass.SetRestoreWriteResumer(lab.adapter.ResumeWrites)
	pass.RecoverInterruptedInPlaceRestores(lab.ctx)
	say("another server's pass has looked")

	for click := 2; click <= 4; click++ {
		began := time.Now()
		err := s.restorer.Restore(lab.ctx, lab.adapter, lab.sourceID, s.request(domain.RestoreRequest{BackupID: s.asked}))
		s.restorer.newBackups.Wait()
		t.Logf("click %d: %.0f s, the customer reads: %s", click, time.Since(began).Seconds(), publicRestoreFailureOrDone(err))
		say(fmt.Sprintf("after click %d", click))
		if err == nil {
			break
		}
		t.Errorf("click %d was refused", click)
		var said *InPlaceRestoreError
		if errors.As(err, &said) && strings.Contains(strings.ToLower(said.Public), "nothing was changed") {
			t.Errorf("click %d says that nothing was changed, but the old database is gone", click)
		}
	}
	if row := s.row(t); row.Status != string(domain.StatusActive) {
		lab.dumpBackupState(t, lab.sourceID)
		t.Fatalf("the customer does not get out: %s %q", row.Status, row.FailureReason)
	}
	if got := lab.checksums(t, lab.sourceID); got != s.want {
		t.Errorf("rows %s, want those of the backup asked for %s", got, s.want)
	}
}

func (s *secondClick) request(req domain.RestoreRequest) domain.RestoreRequest {
	req.Mode, req.ConfirmReplace, req.TargetProjectID = domain.RestoreModeInPlace, true, s.lab.sourceID
	return req
}

// stopWhileFilling runs a restore whose server stops right after the new cluster was ordered: its run never goes on, and it no
// longer holds the project.
func (s *secondClick) stopWhileFilling(t *testing.T, req domain.RestoreRequest) {
	t.Helper()
	lab := s.lab
	kube := &stoppingKube{KubeClient: lab.client, stopped: make(chan struct{})}
	first := NewK8sBackupAdapter(kube, StaticBackupStorage(lab.store))
	first.SetBackupCredentials(lab.issuer)
	first.SetArchiveReader(AWSArchiveReaderFactory(true))
	first.SetInstanceStore(s.world.instances)
	ended := make(chan error, 1)
	go func() {
		ended <- s.restorer.Restore(context.WithValue(lab.ctx, restoreJobKey{}, "job-1"), first, lab.sourceID, s.request(req))
	}()
	select {
	case <-kube.stopped:
	case err := <-ended:
		t.Fatalf("the restore ended before its server could stop: %v", err)
	case <-time.After(20 * time.Minute):
		t.Fatal("the restore never ordered the new cluster")
	}
	s.world.loseLease()
}

// stoppingKube is the cluster as a server sees it that stops once it has ordered the recovered cluster.
type stoppingKube struct {
	k8s.KubeClient
	once    sync.Once
	stopped chan struct{}
}

func (k *stoppingKube) ApplyCRD(ctx context.Context, gvr schema.GroupVersionResource, namespace string, obj *unstructured.Unstructured) error {
	err := k.KubeClient.ApplyCRD(ctx, gvr, namespace, obj)
	if err == nil && gvr == k8s.CNPGClusterGVR {
		k.once.Do(func() { close(k.stopped) })
		select {} // a stopped server never goes on
	}
	return err
}

func (s *secondClick) row(t *testing.T) *domain.DatabaseInstance {
	t.Helper()
	row, err := s.world.instances.FindByProjectID(s.lab.sourceID)
	if err != nil || row == nil {
		t.Fatalf("project row: %v", err)
	}
	return row
}

// overTheNetwork is what a login from the network is answered; the local socket is ours alone.
func (s *secondClick) overTheNetwork() string {
	out, err := s.lab.client.ExecInPod(s.lab.ctx, s.lab.source.Namespace, s.lab.sourceID+"-postgres-1", "postgres", []string{"sh", "-c",
		`PGCONNECT_TIMEOUT=5 PGPASSWORD="$0" psql -h "$(hostname -i)" -U "$1" -d app -tAc "SELECT 'let in'" 2>&1 | tail -1`,
		s.lab.source.Password, s.lab.source.Username})
	if err != nil {
		return "no database pod answers"
	}
	return strings.TrimSpace(out)
}

func publicRestoreFailureOrDone(err error) string {
	if err == nil {
		return "done"
	}
	return publicRestoreFailure(err)
}
