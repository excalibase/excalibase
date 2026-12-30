package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-1284: a database that freezes in the middle of pg_basebackup sends nothing more, and a pause or a deletion
// waits for that backup under a lock all projects share.

// pacedSDK sends chunks, waiting gap before each, and then either ends the stream or says nothing more.
type pacedSDK struct {
	fakeDockerSDK
	chunks int
	gap    time.Duration
	silent bool
}

func (p *pacedSDK) ContainerExecAttach(context.Context, string, container.ExecStartOptions) (dockerHijackedResponse, error) {
	reader, writer := io.Pipe()
	go func() {
		for range p.chunks {
			time.Sleep(p.gap)
			if _, err := writer.Write(encodeStream(1, []byte("tar"))); err != nil {
				return
			}
		}
		if !p.silent {
			_ = writer.Close()
		}
	}()
	// Closing the connection is what ends a read of it.
	return dockerHijackedResponse{Reader: reader, Closer: reader}, nil
}

const testSilence = 300 * time.Millisecond

func backUp(t *testing.T, sdk dockerSDK, dst io.Writer) error {
	t.Helper()
	runner := &DockerBackupRunner{sdk: sdk, silence: testSilence}
	done := make(chan error, 1)
	go func() {
		done <- runner.BasebackupTo(context.Background(), &domain.DatabaseInstance{ProjectID: "p1", Namespace: "c1"}, dst)
	}()
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("the backup is still waiting")
		return nil
	}
}

func TestABaseBackupThatSendsNothingIsEnded(t *testing.T) {
	for name, chunks := range map[string]int{"from the start": 0, "midway": 3} {
		t.Run(name, func(t *testing.T) {
			err := backUp(t, &pacedSDK{chunks: chunks, silent: true}, io.Discard)
			if !errors.Is(err, errBackupSilent) {
				t.Errorf("BasebackupTo = %v", err)
			}
		})
	}
}

func TestASlowBaseBackupThatKeepsMovingIsNotEnded(t *testing.T) {
	var dst bytes.Buffer
	// Three times the limit in all, never a third of it without a byte.
	err := backUp(t, &pacedSDK{chunks: 12, gap: testSilence / 4}, &dst)
	if err != nil || dst.Len() != 12*len("tar") {
		t.Errorf("BasebackupTo = %v, %d bytes", err, dst.Len())
	}
}

type slowWriter struct{ pause time.Duration }

func (w slowWriter) Write(p []byte) (int, error) {
	time.Sleep(w.pause)
	return len(p), nil
}

// A store that takes its time holds the stream back: the database is not the one that is silent.
func TestABaseBackupHeldBackByItsStoreIsNotEnded(t *testing.T) {
	if err := backUp(t, &pacedSDK{chunks: 3}, slowWriter{2 * testSilence}); err != nil {
		t.Errorf("BasebackupTo = %v", err)
	}
}

// adapterBackups is the pause's way to a real Docker adapter.
type adapterBackups struct {
	*scriptedBackups
	adapter *DockerBackupAdapter
	inst    *domain.DatabaseInstance
	ended   chan error
}

func (b adapterBackups) TriggerManualBackup(ctx context.Context, _ string) (map[string]interface{}, error) {
	_, err := b.adapter.TriggerManual(ctx, b.inst)
	b.ended <- err
	return nil, err
}

func TestASilentBaseBackupFailsAndLetsAnotherProjectResume(t *testing.T) {
	adapter, _, _, uploader, records := setupDockerAdapter(t)
	adapter.runner = &DockerBackupRunner{sdk: &pacedSDK{chunks: 2, silent: true}, silence: testSilence}
	on := true
	f := newObservedPause(t)
	backups := adapterBackups{f.backups, adapter, &domain.DatabaseInstance{ProjectID: observedPauseProject, Namespace: "c1", BackupEnabled: &on}, make(chan error, 1)}
	svc := NewPauseService(PauseServiceConfig{Instances: f.store, Backups: backups,
		Pausers: map[domain.DeploymentMode]provisioner.Pauser{domain.ModeK8s: f.pauser}, Replication: &restartRecorder{log: &f.pauser.log}})
	if err := f.store.Create(&domain.DatabaseInstance{ProjectID: "other", OrgID: "org", Namespace: "other", DeploymentMode: domain.ModeK8s, Status: "PAUSED"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.StartPause(context.Background(), observedPauseProject, domain.PauseReasonManual, nil); err != nil {
		t.Fatal(err)
	}
	resumed := make(chan error, 1)
	go func() { resumed <- svc.Resume(context.Background(), "other") }()
	select {
	case err := <-backups.ended:
		if !errors.Is(err, errBackupSilent) {
			t.Errorf("the backup ended with %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the backup is still waiting")
	}
	select {
	case err := <-resumed:
		if err != nil {
			t.Errorf("resume of the other project: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the other project's resume still waits 5s after the backup ended")
	}
	saved, _ := records.ListByProject(context.Background(), observedPauseProject)
	if len(saved) != 1 || saved[0].Status != "FAILED" || len(uploader.objects) != 0 {
		t.Errorf("records %+v, objects %d", saved, len(uploader.objects))
	}
}
