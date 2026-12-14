package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// fakeStarter plays the pause service's start of a stopped database; it notes how many dumps had run before it.
type fakeStarter struct {
	started   []string
	err       error
	dumpsSeen *fakeDumpStreamer
	dumpedAt  int
	events    *[]string
}

func (f *fakeStarter) StartForBackup(_ context.Context, inst *domain.DatabaseInstance) error {
	f.started = append(f.started, inst.Namespace)
	if f.dumpsSeen != nil {
		f.dumpedAt = len(f.dumpsSeen.commands)
	}
	if f.events != nil {
		*f.events = append(*f.events, "start")
	}
	return f.err
}

func TestAStoppedDatabaseIsStartedBeforeItsHeldBackupOnBothModes(t *testing.T) {
	for _, mode := range []domain.DeploymentMode{domain.ModeDocker, domain.ModeK8s} {
		f := newHeldFixture(t, true)
		dumper := f.k8s
		if mode == domain.ModeDocker {
			dumper = f.docker
		}
		starter := &fakeStarter{dumpsSeen: dumper}
		f.writer.SetStarter(starter)
		inst := heldTestInstance(mode)
		if err := f.writer.Write(context.Background(), inst); err != nil {
			t.Fatal(err)
		}
		if len(starter.started) != 1 || starter.started[0] != inst.Namespace || starter.dumpedAt != 0 || len(dumper.commands) != 1 {
			t.Fatalf("%s: started %v before %d dumps, then %d dump", mode, starter.started, starter.dumpedAt, len(dumper.commands))
		}
		if record := f.records.only(t); record.status != "COMPLETED" {
			t.Fatalf("%s: a started database's backup completes: %+v", mode, record)
		}
	}
}

func TestAStartThatFailsFailsTheHeldBackupWithItsReasonAndNothingIsDumped(t *testing.T) {
	f := newHeldFixture(t, true)
	f.writer.SetStarter(&fakeStarter{err: errors.New("no room on the server")})
	if err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeDocker)); err != nil {
		t.Fatalf("the failure is recorded, the removal is not stopped by it: %v", err)
	}
	record := f.records.only(t)
	if record.status != "FAILED" || !strings.Contains(record.reason, "no room on the server") || !strings.Contains(record.reason, "start") {
		t.Fatalf("the backup is FAILED with the start's reason: %+v", record)
	}
	if len(f.docker.commands) != 0 || f.uploader.key != "" {
		t.Fatalf("nothing is dumped from a database that did not start: %v", f.docker.commands)
	}
}

// The serverless wake runs first: a database the pool put to sleep is woken through the pool, which marks its route awake.
func TestAServerlessWakeComesBeforeTheStartOfAStoppedDatabase(t *testing.T) {
	f := newHeldFixture(t, true)
	var events []string
	f.writer.SetStarter(&fakeStarter{events: &events})
	f.writer.SetWaker(&fakeEventWaker{events: &events})
	if err := f.writer.Write(context.Background(), heldWakeInstance(domain.ModeK8s)); err != nil {
		t.Fatal(err)
	}
	if strings.Join(events, ",") != "wake,start" {
		t.Fatalf("wake first, then start: %v", events)
	}
}

type fakeEventWaker struct{ events *[]string }

func (f *fakeEventWaker) WakeCluster(context.Context, string, string) error {
	*f.events = append(*f.events, "wake")
	return nil
}

func TestTheProvisioningServiceGivesTheStarterToItsHeldBackupWriter(t *testing.T) {
	svc, _, _ := setupDeletionTest(t)
	starter := &fakeStarter{}
	if svc.SetHeldBackupStarter(starter) {
		t.Fatal("with no held backup writer there is nothing to give it to")
	}
	f := newHeldFixture(t, true)
	svc.SetHeldBackupWriter(f.writer)
	if !svc.SetHeldBackupStarter(starter) {
		t.Fatal("the writer takes the starter")
	}
	if err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeDocker)); err != nil || len(starter.started) != 1 {
		t.Fatalf("the writer starts the database through it: %v %v", err, starter.started)
	}
}
