package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
)

type orderedAppStopper struct {
	events *[]string
	err    error
}

func (o orderedAppStopper) StopProjectWorkloads(context.Context, string) error {
	*o.events = append(*o.events, "stop")
	return o.err
}

func (orderedAppStopper) RestartFunctionRuntime(context.Context, string) error { return nil }

type orderedWriter struct{ events *[]string }

func (o orderedWriter) Write(context.Context, *domain.DatabaseInstance) error {
	*o.events = append(*o.events, "write")
	return nil
}

func heldStepNames(svc *ProvisioningService, deleteBackups bool) string {
	var out []string
	for _, step := range svc.deletionSteps(deleteBackups) {
		out = append(out, step.name)
	}
	return strings.Join(out, ",")
}

func TestAppDisksAreHeldBeforeTheAppWorkloadsAndTheDatabaseGoAndOnlyWhenBackupsAreKept(t *testing.T) {
	svc, _, _ := setupDeletionTest(t)
	events := []string{}
	svc.SetHeldAppDiskWriter(orderedWriter{&events})
	svc.SetProjectWorkloadTeardown(noopTeardown{})
	kept := heldStepNames(svc, false)
	disks, workloads, resources := strings.Index(kept, domain.DeletionStepWriteHeldAppDisks),
		strings.Index(kept, domain.DeletionStepDeleteAppWorkloads), strings.Index(kept, domain.DeletionStepDeleteResources)
	if disks < 0 || workloads < 0 || disks > workloads || workloads > resources {
		t.Fatalf("a disk is read while its volume stands: %s", kept)
	}
	if strings.Contains(heldStepNames(svc, true), domain.DeletionStepWriteHeldAppDisks) {
		t.Fatal("a delete that drops the backups reads no disk")
	}
	bare, _, _ := setupDeletionTest(t)
	if strings.Contains(heldStepNames(bare, false), domain.DeletionStepWriteHeldAppDisks) {
		t.Fatal("with no writer wired there is no step")
	}
}

type noopTeardown struct{}

func (noopTeardown) TeardownProject(context.Context, string, string) error { return nil }

func appDiskStep(t *testing.T, svc *ProvisioningService) deletionStep {
	t.Helper()
	for _, step := range svc.deletionSteps(false) {
		if step.name == domain.DeletionStepWriteHeldAppDisks {
			return step
		}
	}
	t.Fatal("no held app disk step")
	return deletionStep{}
}

func TestTheAppsAreStoppedBeforeTheirDisksAreRead(t *testing.T) {
	svc, _, _ := setupDeletionTest(t)
	svc.SetFeatures(features.NewStatic(features.HeldBackupWriter))
	events := []string{}
	svc.SetProjectWorkloadStopper(orderedAppStopper{events: &events})
	svc.SetHeldAppDiskWriter(orderedWriter{&events})
	if err := appDiskStep(t, svc).run(context.Background(), &domain.DatabaseInstance{ProjectID: testDeletingProj}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(events, ",") != "stop,write" {
		t.Fatalf("events %v", events)
	}
}

// The control of the test above: only the stop differs, and with it failing the disks are not read.
func TestAStopThatFailsFailsTheStepAndNoDiskIsRead(t *testing.T) {
	svc, _, _ := setupDeletionTest(t)
	svc.SetFeatures(features.NewStatic(features.HeldBackupWriter))
	events := []string{}
	svc.SetProjectWorkloadStopper(orderedAppStopper{events: &events, err: errors.New("cannot stop")})
	svc.SetHeldAppDiskWriter(orderedWriter{&events})
	if err := appDiskStep(t, svc).run(context.Background(), &domain.DatabaseInstance{ProjectID: testDeletingProj}); err == nil {
		t.Fatal("a disk with a writer on it is not read")
	}
	if strings.Join(events, ",") != "stop" {
		t.Fatalf("events %v", events)
	}
}

// The control of the two tests above: only the flag differs, and with it off the apps are not stopped early and no disk is read.
func TestWithTheFlagOffTheStepStopsNothingAndReadsNothing(t *testing.T) {
	svc, _, _ := setupDeletionTest(t)
	events := []string{}
	svc.SetProjectWorkloadStopper(orderedAppStopper{events: &events})
	svc.SetHeldAppDiskWriter(orderedWriter{&events})
	if err := appDiskStep(t, svc).run(context.Background(), &domain.DatabaseInstance{ProjectID: testDeletingProj}); err != nil {
		t.Fatal(err)
	}
	if len(events) != 0 {
		t.Fatalf("events %v", events)
	}
}
