package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// fakeSleepWaker plays the pool's wake: it records what it was asked and what the dump saw of it.
type fakeSleepWaker struct {
	woken     []string
	err       error
	dumpsSeen *fakeDumpStreamer
	dumpedAt  int
}

func (f *fakeSleepWaker) WakeCluster(_ context.Context, namespace, cluster string) error {
	f.woken = append(f.woken, namespace+"/"+cluster)
	if f.dumpsSeen != nil {
		f.dumpedAt = len(f.dumpsSeen.commands)
	}
	return f.err
}

func heldWakeInstance(mode domain.DeploymentMode) *domain.DatabaseInstance {
	inst := heldTestInstance(mode)
	inst.Infra = domain.InfraNames{ClusterName: "c1", VaultKey: "v", CDCKey: "c", BackupPrefix: "b", SecretPrefix: "s", HostLabel: "h"}
	return inst
}

func TestASleepingDatabaseIsWokenBeforeItsHeldBackupIsDumped(t *testing.T) {
	f := newHeldFixture(t, true)
	waker := &fakeSleepWaker{dumpsSeen: f.k8s}
	f.writer.SetWaker(waker)
	if err := f.writer.Write(context.Background(), heldWakeInstance(domain.ModeK8s)); err != nil {
		t.Fatal(err)
	}
	if len(waker.woken) != 1 || waker.woken[0] != "org-1-"+heldTestDatabase+"/c1-postgres" {
		t.Fatalf("the cluster of the database is woken: %v", waker.woken)
	}
	if waker.dumpedAt != 0 || len(f.k8s.commands) != 1 {
		t.Fatalf("the wake comes first (dumps before it: %d), then one dump (%d)", waker.dumpedAt, len(f.k8s.commands))
	}
	if record := f.records.only(t); record.status != "COMPLETED" {
		t.Fatalf("a woken database's backup completes: %+v", record)
	}
}

// The control of the test below: the same removal with a wake that works is dumped, so the refusal is the wake's.
func TestAWakeThatFailsFailsTheBackupWithItsReasonAndNothingIsDumped(t *testing.T) {
	f := newHeldFixture(t, true)
	waker := &fakeSleepWaker{err: errors.New("no room on the server to wake it")}
	f.writer.SetWaker(waker)
	if err := f.writer.Write(context.Background(), heldWakeInstance(domain.ModeK8s)); err != nil {
		t.Fatalf("the failure is recorded, the removal is not stopped by it: %v", err)
	}
	record := f.records.only(t)
	if record.status != "FAILED" || !strings.Contains(record.reason, "no room on the server") || !strings.Contains(record.reason, "wake") {
		t.Fatalf("the backup is FAILED with the wake's reason: %+v", record)
	}
	if len(f.k8s.commands) != 0 || f.uploader.key != "" {
		t.Fatalf("nothing is dumped from a database that did not wake: %v", f.k8s.commands)
	}
}

func TestAWakeThatTimesOutFailsTheBackup(t *testing.T) {
	f := newHeldFixture(t, true)
	f.writer.SetWaker(&fakeSleepWaker{err: context.DeadlineExceeded})
	if err := f.writer.Write(context.Background(), heldWakeInstance(domain.ModeK8s)); err != nil {
		t.Fatal(err)
	}
	record := f.records.only(t)
	if record.status != "FAILED" || !strings.Contains(record.reason, "deadline") {
		t.Fatalf("a wake past its bound is recorded: %+v", record)
	}
}

func TestADatabaseWithNoWakerIsDumpedAsItWasBefore(t *testing.T) {
	f := newHeldFixture(t, true)
	if err := f.writer.Write(context.Background(), heldWakeInstance(domain.ModeK8s)); err != nil {
		t.Fatal(err)
	}
	if record := f.records.only(t); record.status != "COMPLETED" || len(f.k8s.commands) != 1 {
		t.Fatalf("%+v", record)
	}
}

// A single host has no pool and no sleep, and a MySQL database has no serverless mode: neither is woken.
func TestOnlyAKubernetesPostgresDatabaseIsWoken(t *testing.T) {
	for name, inst := range map[string]*domain.DatabaseInstance{
		"single host": heldWakeInstance(domain.ModeDocker),
		"mysql": func() *domain.DatabaseInstance {
			i := heldWakeInstance(domain.ModeK8s)
			i.DBType = domain.MySQL
			return i
		}(),
	} {
		t.Run(name, func(t *testing.T) {
			f := newHeldFixture(t, true)
			waker := &fakeSleepWaker{err: errors.New("must not be asked")}
			f.writer.SetWaker(waker)
			if err := f.writer.Write(context.Background(), inst); err != nil {
				t.Fatal(err)
			}
			if len(waker.woken) != 0 || f.records.only(t).status != "COMPLETED" {
				t.Fatalf("woken %v", waker.woken)
			}
		})
	}
}

func TestADatabaseWithoutInfraNamesFailsTheBackupInsteadOfGuessingACluster(t *testing.T) {
	f := newHeldFixture(t, true)
	waker := &fakeSleepWaker{}
	f.writer.SetWaker(waker)
	inst := heldTestInstance(domain.ModeK8s)
	inst.Infra = domain.InfraNames{}
	if err := f.writer.Write(context.Background(), inst); err != nil {
		t.Fatal(err)
	}
	record := f.records.only(t)
	if record.status != "FAILED" || !strings.Contains(record.reason, domain.ErrInfraNamesMissing.Error()) || len(f.k8s.commands) != 0 {
		t.Fatalf("the backup is FAILED because the names are missing, and nothing is dumped: %+v", record)
	}
	if len(waker.woken) != 0 {
		t.Fatalf("no cluster name, no guess: woke %v", waker.woken)
	}
}

func TestAnAlreadyCompletedBackupDoesNotWakeTheDatabaseAgain(t *testing.T) {
	f := newHeldFixture(t, true)
	f.records.completed = true
	waker := &fakeSleepWaker{}
	f.writer.SetWaker(waker)
	if err := f.writer.Write(context.Background(), heldWakeInstance(domain.ModeK8s)); err != nil {
		t.Fatal(err)
	}
	if len(waker.woken) != 0 {
		t.Fatal("a retried removal with a finished backup leaves the database asleep")
	}
}

func TestTheWakeBoundIsMinutesNotTheWholeBackupTimeout(t *testing.T) {
	if HeldBackupWakeTimeout <= 0 || HeldBackupWakeTimeout > 30*time.Minute || HeldBackupWakeTimeout >= heldBackupTimeout {
		t.Fatalf("a wake has its own bound: %s", HeldBackupWakeTimeout)
	}
}

type hangingWaker struct{}

func (hangingWaker) WakeCluster(ctx context.Context, _, _ string) error {
	<-ctx.Done()
	return ctx.Err()
}

func TestAWakeThatNeverReturnsIsStoppedAtItsBoundAndTheBackupFails(t *testing.T) {
	f := newHeldFixture(t, true)
	f.writer.SetWaker(hangingWaker{})
	f.writer.SetWakeTimeout(30 * time.Millisecond)
	if err := f.writer.Write(context.Background(), heldWakeInstance(domain.ModeK8s)); err != nil {
		t.Fatal(err)
	}
	if record := f.records.only(t); record.status != "FAILED" || len(f.k8s.commands) != 0 {
		t.Fatalf("%+v", record)
	}
}

func TestTheProvisioningServiceGivesTheWakerToItsHeldBackupWriter(t *testing.T) {
	svc, _, _ := setupDeletionTest(t)
	waker := &fakeSleepWaker{}
	if svc.SetHeldBackupWaker(waker) {
		t.Fatal("with no held backup writer there is nothing to give it to")
	}
	f := newHeldFixture(t, true)
	svc.SetHeldBackupWriter(f.writer)
	if !svc.SetHeldBackupWaker(waker) {
		t.Fatal("the writer takes the waker")
	}
	if err := f.writer.Write(context.Background(), heldWakeInstance(domain.ModeK8s)); err != nil || len(waker.woken) != 1 {
		t.Fatalf("the writer uses it: %v %v", err, waker.woken)
	}
}
