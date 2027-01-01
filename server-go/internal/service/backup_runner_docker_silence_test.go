package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1284: a database that freezes in the middle of pg_basebackup sends nothing more, and a pause or a deletion
// waits for that backup. Another project does not (EXC-1377).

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
	began   chan struct{}
	ended   chan error
}

func (b adapterBackups) TriggerManualBackup(ctx context.Context, _ string) (map[string]interface{}, error) {
	close(b.began)
	_, err := b.adapter.TriggerManual(ctx, b.inst)
	b.ended <- err
	return nil, err
}

// pauseEnds is far more than a pause or resume here needs. Only one that hangs reaches it.
const pauseEnds = 30 * time.Second

// overBeforeTheTest keeps the test's directories until work that writes into them is over, however the test ends.
func overBeforeTheTest(t *testing.T, work string, over <-chan struct{}) {
	t.Helper()
	t.Cleanup(func() {
		select {
		case <-over:
		case <-time.After(pauseEnds):
			t.Errorf("%s still runs %s after the test", work, pauseEnds)
		}
	})
}

// pauseBesideAnother is a pause that backs up through adapter, and another project that asks to be resumed while
// that backup runs. Both write their project's row last, so the test waits for both. change, when given, alters
// the service before the pause.
func pauseBesideAnother(t *testing.T, adapter *DockerBackupAdapter, change func(*PauseService)) (ended, resumed chan error) {
	t.Helper()
	f := newObservedPause(t)
	backups := adapterBackups{f.backups, adapter, backupInstance(observedPauseProject), make(chan struct{}), make(chan error, 1)}
	svc := NewPauseService(PauseServiceConfig{Instances: f.store, Backups: backups,
		Pausers: map[domain.DeploymentMode]provisioner.Pauser{domain.ModeK8s: f.pauser}, Replication: &restartRecorder{log: &f.pauser.log}})
	if change != nil {
		change(svc)
	}
	if err := f.store.Create(&domain.DatabaseInstance{ProjectID: "other", OrgID: "org", Namespace: "other", DeploymentMode: domain.ModeK8s, Status: "PAUSED"}); err != nil {
		t.Fatal(err)
	}
	paused := make(chan struct{})
	if _, err := svc.StartPause(context.Background(), observedPauseProject, domain.PauseReasonManual, func(error) { close(paused) }); err != nil {
		t.Fatal(err)
	}
	overBeforeTheTest(t, "the pause", paused)
	select {
	case <-backups.began:
	case <-paused:
		t.Fatal("the pause ended without a backup")
	case <-time.After(pauseEnds):
		t.Fatalf("the backup did not begin within %s", pauseEnds)
	}
	resumed = make(chan error, 1)
	answered := make(chan struct{})
	go func() { defer close(answered); resumed <- svc.Resume(context.Background(), "other") }()
	overBeforeTheTest(t, "the other project's resume", answered)
	return backups.ended, resumed
}

// resumes waits for the other project's resume. A machine that is slow to write its rows is not a resume that hangs.
func resumes(t *testing.T, resumed <-chan error) {
	t.Helper()
	select {
	case err := <-resumed:
		if err != nil {
			t.Errorf("resume of the other project: %v", err)
		}
	case <-time.After(pauseEnds):
		t.Fatalf("the other project's resume still waits after %s", pauseEnds)
	}
}

// busyMachine starts the pause late and is slow to write a row. It counts the rows written.
type busyMachine struct {
	storage.InstanceStore
	written map[string]*atomic.Int32
}

func (b *busyMachine) slow(svc *PauseService) {
	b.InstanceStore, svc.instances = svc.instances, b
	b.written = map[string]*atomic.Int32{observedPauseProject: {}, "other": {}}
	svc.SetBackgroundRunner(func(run func()) { go func() { time.Sleep(testSilence); run() }() })
}

func (b *busyMachine) Update(inst *domain.DatabaseInstance) error {
	return b.count(inst, b.InstanceStore.Update(inst))
}

func (b *busyMachine) UpdateIfStatus(inst *domain.DatabaseInstance, expected string) error {
	time.Sleep(testSilence)
	return b.count(inst, b.InstanceStore.UpdateIfStatus(inst, expected))
}

func (b *busyMachine) count(inst *domain.DatabaseInstance, err error) error {
	b.written[inst.ProjectID].Add(1)
	return err
}

// silentAdapter has a database that stops sending; its backup is given up after silence.
func silentAdapter(t *testing.T, silence time.Duration) *DockerBackupAdapter {
	t.Helper()
	adapter, _, _, _, _ := setupDockerAdapter(t)
	adapter.runner = &DockerBackupRunner{sdk: &pacedSDK{chunks: 2, silent: true}, silence: silence}
	return adapter
}

// A test that gives up early leaves a pause and a resume behind. Its directories go only after their last rows.
func TestAPauseAndAResumeAreOverBeforeTheirTestIs(t *testing.T) {
	machine := &busyMachine{}
	t.Run("gives up early", func(t *testing.T) { pauseBesideAnother(t, silentAdapter(t, testSilence), machine.slow) })
	for project, rows := range machine.written {
		// The first row says that the work began, the second how it ended.
		if rows.Load() != 2 {
			t.Errorf("%s: %d rows written when the test was over, want 2", project, rows.Load())
		}
	}
}

// The silent backup is given up only seconds later: the other project is resumed long before that.
func TestTheOtherProjectsResumeDoesNotWaitForASilentBackup(t *testing.T) {
	ended, resumed := pauseBesideAnother(t, silentAdapter(t, 10*testSilence), nil)
	resumes(t, resumed)
	if len(ended) != 0 {
		t.Error("the other project was resumed only after the backup ended")
	}
}

func TestASilentBaseBackupFailsAndLetsAnotherProjectResume(t *testing.T) {
	adapter, _, _, uploader, records := setupDockerAdapter(t)
	adapter.runner = &DockerBackupRunner{sdk: &pacedSDK{chunks: 2, silent: true}, silence: testSilence}
	ended, resumed := pauseBesideAnother(t, adapter, nil)
	select {
	case err := <-ended:
		if !errors.Is(err, errBackupSilent) {
			t.Errorf("the backup ended with %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the backup is still waiting")
	}
	resumes(t, resumed)
	saved, _ := records.ListByProject(context.Background(), observedPauseProject)
	if len(saved) != 1 || saved[0].Status != "FAILED" || len(uploader.objects) != 0 {
		t.Errorf("records %+v, objects %d", saved, len(uploader.objects))
	}
}
