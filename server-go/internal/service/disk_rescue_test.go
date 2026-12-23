package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"k8s.io/apimachinery/pkg/api/resource"
)

// newRescueLab is a Free database on its plan's own 5Gi disk.
func newRescueLab(t *testing.T) *guardLab {
	t.Helper()
	lab := newGuardLab(t)
	cluster := k8s.WithStorageSize(opsCluster(t, lab.mock), "5Gi")
	if err := lab.mock.UpdateCRD(context.Background(), k8s.CNPGClusterGVR, testOpsDBNS, cluster); err != nil {
		t.Fatal(err)
	}
	if err := lab.svc.store.(interface {
		UpdateStorageSizeIfStatus(string, string, string) error
	}).UpdateStorageSizeIfStatus(testOpsDB, "5Gi", "ACTIVE"); err != nil {
		t.Fatal(err)
	}
	return lab
}

func (l *guardLab) disks() (recorded, asked string) {
	l.t.Helper()
	inst, err := l.svc.store.FindByProjectID(testOpsDB)
	if err != nil {
		l.t.Fatal(err)
	}
	return inst.StorageSize, clusterField(l.t, opsCluster(l.t, l.mock), "storage", "size")
}

func (l *guardLab) wantDisks(want string) {
	l.t.Helper()
	if recorded, asked := l.disks(); recorded != want || asked != want {
		l.t.Fatalf("recorded %s, asked %s, want %s", recorded, asked, want)
	}
}

func (l *guardLab) platformAlerts(prefix string) int {
	n := 0
	for _, alert := range l.alerts.GetActiveAlertsForProject("") {
		if strings.HasPrefix(alert.Metric, prefix) {
			n++
		}
	}
	return n
}

func TestAFullFreeDatabaseGetsOneGigabyteOnce(t *testing.T) {
	lab := newRescueLab(t)
	lab.disk.availableKiB = kib(0.3)
	lab.looks(1)
	lab.wantHeld(true)
	lab.wantDisks("6Gi")
	lab.looks(5)
	lab.wantDisks("6Gi")
}

func TestTheExtraGigabyteIsNotRoomForData(t *testing.T) {
	lab := newRescueLab(t)
	lab.disk.availableKiB = kib(0.3)
	lab.looks(1)
	// 2 GiB free on the grown disk is 1 GiB free of the plan's: under the 1.125 GiB it takes to write again.
	lab.disk.availableKiB = kib(2)
	lab.clock = lab.clock.Add(time.Hour)
	lab.looks(3)
	lab.wantHeld(true)
	lab.disk.availableKiB = kib(2.3)
	lab.looks(2)
	lab.wantHeld(false)
}

func TestADatabaseAlreadyGivenIsNotGivenAgain(t *testing.T) {
	lab := newRescueLab(t)
	lab.disk.availableKiB = kib(0.3)
	lab.looks(1)
	lab.disk.availableKiB = kib(3)
	lab.clock = lab.clock.Add(time.Hour)
	lab.looks(2)
	lab.wantHeld(false)
	lab.disk.availableKiB = kib(0.3)
	lab.looks(2)
	lab.wantHeld(true)
	lab.wantDisks("6Gi")
}

func TestNoRoomOnTheServerLeavesItReadOnlyAndTellsStaff(t *testing.T) {
	lab := newRescueLab(t)
	lab.mock.VolumeExpansionError = errors.New("no room")
	lab.disk.availableKiB = kib(0.3)
	if err := lab.look(); err == nil {
		t.Fatal("no error")
	}
	lab.wantHeld(true)
	lab.wantDisks("5Gi")
	if lab.platformAlerts(staffNoRescueMetric) != 1 {
		t.Fatal("staff not told")
	}
	if got := lab.notices.last(); !got.held {
		t.Fatal("owners not told")
	}
	lab.mock.VolumeExpansionError = nil
	lab.looks(1)
	lab.wantDisks("6Gi")
	if lab.platformAlerts(staffNoRescueMetric) != 0 {
		t.Fatal("the alert stayed")
	}
}

func TestADatabaseDownOnAFullDiskGetsItsGigabyteAndItsVolumesGrown(t *testing.T) {
	lab := newRescueLab(t)
	cluster := opsCluster(t, lab.mock)
	cluster.Object["status"] = map[string]interface{}{"phase": k8s.ClusterNotEnoughDisk}
	if err := lab.mock.UpdateCRD(context.Background(), k8s.CNPGClusterGVR, testOpsDBNS, cluster); err != nil {
		t.Fatal(err)
	}
	lab.disk.readErr = errors.New("container not found")
	lab.looks(1)
	lab.wantDisks("6Gi")
	grown := "GrowClusterVolumes:" + testOpsDBNS + "/" + testOpsDBPostgres + "=6Gi"
	if !slices.Contains(lab.mock.Calls, grown) {
		t.Fatalf("volumes not grown: %v", lab.mock.Calls)
	}
	if lab.platformAlerts(staffDownMetric) != 1 {
		t.Fatal("staff not told")
	}
}

func TestAPaidPlanOrADiskAlreadyLargerGetsNothing(t *testing.T) {
	lab := newRescueLab(t)
	for _, inst := range []*domain.DatabaseInstance{
		{Tier: domain.Standard, StorageSize: "50Gi"},
		{Tier: domain.Free, StorageSize: "50Gi"},
	} {
		state, err := lab.guard.rescueOf(context.Background(), inst)
		if err != nil || state.due || state.given {
			t.Fatalf("%s %s: %+v %v", inst.Tier, inst.StorageSize, state, err)
		}
	}
}

func TestTheGrownDiskStillFitsThePlanForARestoreAndAPlanChange(t *testing.T) {
	free, _ := config.GetTierConfig(domain.Free)
	standard, _ := config.GetTierConfig(domain.Standard)
	for disk, want := range map[string]bool{"5Gi": true, "6Gi": true, "7Gi": false} {
		if got, err := diskWithinPlan(resource.MustParse(disk), free); err != nil || got != want {
			t.Errorf("free %s: %v", disk, got)
		}
	}
	if within, err := diskWithinPlan(resource.MustParse("501Gi"), standard); err != nil || within {
		t.Error("a plan whose disk grows took more than its maximum")
	}
	restored, err := restoreDisk(&domain.DatabaseInstance{ProjectID: "p", DBType: domain.PostgreSQL, StorageSize: "6Gi"}, free)
	if err != nil || restored != "6Gi" {
		t.Fatalf("restore: %q %v", restored, err)
	}
}

func TestAProjectWithNoRecordedDiskStillHasItsGigabyteComing(t *testing.T) {
	lab := newRescueLab(t)
	state, err := lab.guard.rescueOf(context.Background(), &domain.DatabaseInstance{Tier: domain.Free})
	if err != nil || !state.due || state.given {
		t.Fatalf("%+v %v", state, err)
	}
}
