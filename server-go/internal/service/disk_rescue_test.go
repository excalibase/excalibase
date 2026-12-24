package service

import (
	"context"
	"errors"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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

// grown is what df reads once the volume has its extra gigabyte.
func (l *guardLab) grown() { l.disk.sizeKiB = guardDiskSizeKiB + kib(0.97) }

func TestTheExtraGigabyteIsNotRoomForData(t *testing.T) {
	lab := newRescueLab(t)
	lab.disk.availableKiB = kib(0.3)
	lab.looks(1)
	lab.grown()
	// 1.6 GiB free on the grown disk is 0.6 GiB free of the plan's: under the 0.75 GiB it takes to write again.
	lab.disk.availableKiB = kib(1.6)
	lab.clock = lab.clock.Add(time.Hour)
	lab.looks(3)
	lab.wantHeld(true)
	lab.disk.availableKiB = kib(2)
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
	large := k8s.WithStorageSize(opsCluster(t, lab.mock), "50Gi")
	for _, tier := range []domain.TierType{domain.Standard, domain.Free} {
		state, err := lab.guard.rescueOf(context.Background(), &domain.DatabaseInstance{Tier: tier}, large, 0)
		if err != nil || state.due || state.given {
			t.Fatalf("%s: %+v %v", tier, state, err)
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
	if err != nil || restored != "5Gi" {
		t.Fatalf("restore: %q %v", restored, err)
	}
}

func TestAProjectWithNoRecordedDiskStillHasItsGigabyteComing(t *testing.T) {
	lab := newRescueLab(t)
	state, err := lab.guard.rescueOf(context.Background(), &domain.DatabaseInstance{Tier: domain.Free}, opsCluster(t, lab.mock), 0)
	if err != nil || !state.due || state.given {
		t.Fatalf("%+v %v", state, err)
	}
}

// Recorded 6Gi on a 5Gi volume: a crash between the two writes. It gets its gigabyte on the next hold.
func TestARecordedButNeverWrittenGigabyteIsGiven(t *testing.T) {
	lab := newRescueLab(t)
	if err := lab.svc.store.(interface {
		UpdateStorageSizeIfStatus(string, string, string) error
	}).UpdateStorageSizeIfStatus(testOpsDB, "6Gi", "ACTIVE"); err != nil {
		t.Fatal(err)
	}
	lab.disk.availableKiB = kib(0.3)
	lab.looks(2)
	lab.wantDisks("6Gi")
}

// Asked for and not there: the volume decides, and the growth is asked again.
func TestAVolumeThatDidNotGrowIsReadAsItIsAndAskedAgain(t *testing.T) {
	lab := newRescueLab(t)
	lab.disk.availableKiB = kib(0.3)
	lab.looks(1)
	lab.wantDisks("6Gi")
	lab.disk.availableKiB = kib(2) // room freed; the volume is still 5Gi
	lab.clock = lab.clock.Add(time.Hour)
	lab.looks(3)
	lab.wantHeld(false)
	asked := "GrowClusterVolumes:" + testOpsDBNS + "/" + testOpsDBPostgres + "=6Gi"
	if !slices.Contains(lab.mock.Calls, asked) {
		t.Fatalf("not asked again: %v", lab.mock.Calls)
	}
}

// A smaller Free disk in the plan settings changes nothing for a database that has more.
func TestALowerPlanDiskDoesNotTakeAGigabyteFromAnExistingDatabase(t *testing.T) {
	lab := newRescueLab(t)
	free, _ := config.GetTierConfig(domain.Free)
	free.StorageSize, free.MaxStorageSize = "4Gi", "4Gi"
	lab.svc.SetTierStore(fakeTierStore{m: map[domain.TierType]config.TierConfig{domain.Free: free}})
	lab.disk.availableKiB = kib(1.5)
	lab.looks(3)
	lab.wantHeld(false)
	lab.wantDisks("5Gi")
}

// Our own uploads filling the disk must not use up the customer's one gigabyte.
func TestAFailedUploadDoesNotSpendTheExtraGigabyte(t *testing.T) {
	lab := newRescueLab(t)
	lab.disk.availableKiB, lab.disk.waiting = kib(0.3), 100
	lab.disk.archiver = "900|40|t"
	lab.looks(2)
	lab.wantHeld(true)
	lab.wantDisks("5Gi")
}

// A down database whose volume patch fails once: the record and the cluster end up saying the same.
func TestAFailedVolumePatchLeavesRecordAndClusterAgreeing(t *testing.T) {
	lab := newRescueLab(t)
	cluster := opsCluster(t, lab.mock)
	cluster.Object["status"] = map[string]interface{}{"phase": k8s.ClusterNotEnoughDisk}
	if err := lab.mock.UpdateCRD(context.Background(), k8s.CNPGClusterGVR, testOpsDBNS, cluster); err != nil {
		t.Fatal(err)
	}
	lab.svc.k8sClient = &failOncePatch{MockClient: lab.mock}
	if err := lab.look(); err == nil {
		t.Fatal("the failed patch was not reported")
	}
	lab.wantDisks("6Gi")
	lab.looks(1)
	lab.wantDisks("6Gi")
	grown := "GrowClusterVolumes:" + testOpsDBNS + "/" + testOpsDBPostgres + "=6Gi"
	if !slices.Contains(lab.mock.Calls, grown) {
		t.Fatalf("not asked again: %v", lab.mock.Calls)
	}
}

type failOncePatch struct {
	*k8s.MockClient
	failed bool
}

func (f *failOncePatch) GrowClusterVolumes(ctx context.Context, namespace, clusterName, size string) error {
	if !f.failed {
		f.failed = true
		return errors.New("patch refused")
	}
	return f.MockClient.GrowClusterVolumes(ctx, namespace, clusterName, size)
}

// The owners are told of the gigabyte only when the volume really has it.
func TestTheOwnersAreToldOfTheGigabyteOnceTheVolumeHasIt(t *testing.T) {
	lab := newRescueLab(t)
	lab.disk.availableKiB = kib(0.3)
	lab.looks(2)
	if len(lab.notices.told) != 0 {
		t.Fatalf("told before the volume grew: %+v", lab.notices.told)
	}
	lab.grown()
	lab.disk.availableKiB = kib(1.3)
	lab.looks(1)
	if got := lab.notices.last(); got != (heldNotice{held: true, rescued: true}) {
		t.Fatalf("told %+v", got)
	}
}

// Storage that refuses to grow: staff are told, and the owners' warning promises nothing.
func TestStorageThatDoesNotGrowTellsStaffAndPromisesNothing(t *testing.T) {
	lab := newRescueLab(t)
	lab.disk.availableKiB = kib(0.3)
	lab.looks(2)
	lab.clock = lab.clock.Add(guardGrowGrace)
	lab.looks(1)
	if got := lab.notices.last(); got != (heldNotice{held: true}) {
		t.Fatalf("told %+v", got)
	}
	if lab.platformAlerts(staffNotGrownMetric) != 1 {
		t.Fatal("staff not told")
	}
	lab.grown()
	lab.disk.availableKiB = kib(1.3)
	lab.looks(1)
	if lab.platformAlerts(staffNotGrownMetric) != 0 {
		t.Fatal("the alert stayed")
	}
}

// Two copies, on two servers: the gigabyte is asked for only when both have room for it.
func twoServerRescueLab(t *testing.T, rooms map[string]int64) *guardLab {
	t.Helper()
	lab := newRescueLab(t)
	withVolumeRoom(lab.svc, lab.mock, rooms)
	lab.mock.Pods[testOpsDBNS] = append(lab.mock.Pods[testOpsDBNS], corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "ops-db-postgres-2", Labels: map[string]string{"cnpg.io/cluster": testOpsDBPostgres, "cnpg.io/podRole": "instance"}},
		Spec:       corev1.PodSpec{NodeName: "node-1"},
	})
	return lab
}

func TestTheGigabyteIsGivenWhenEveryServerHasRoom(t *testing.T) {
	lab := twoServerRescueLab(t, map[string]int64{"node-0": 2 * gibibyte, "node-1": 2 * gibibyte})
	lab.disk.availableKiB = kib(0.3)
	lab.looks(1)
	lab.wantDisks("6Gi")
}

func TestNoRoomOnOneServerKeepsTheGigabyteForLater(t *testing.T) {
	lab := twoServerRescueLab(t, map[string]int64{"node-0": 2 * gibibyte, "node-1": gibibyte / 2})
	lab.disk.availableKiB = kib(0.3)
	if err := lab.look(); !errors.Is(err, ErrDiskRoomShort) {
		t.Fatalf("err = %v", err)
	}
	lab.wantHeld(true)
	lab.wantDisks("5Gi")
	if got := lab.notices.last(); got != (heldNotice{held: true}) {
		t.Fatalf("told %+v", got)
	}
	_ = lab.look()
	if lab.platformAlerts(staffNoRescueMetric) != 1 {
		t.Fatal("staff are told once")
	}

	lab.mock.VolumeRoom["node-1"] = 2 * gibibyte
	lab.clock = lab.clock.Add(time.Hour)
	lab.looks(1)
	lab.wantDisks("6Gi")
	// The volume has not had time to grow: that is not yet a refusal.
	lab.looks(1)
	if lab.platformAlerts(staffNoRescueMetric) != 0 || lab.platformAlerts(staffNotGrownMetric) != 0 {
		t.Fatalf("alerts left: %v", lab.alerts.GetActiveAlertsForProject(""))
	}
}

// A database that is down: no claim is asked for more on a server without room.
func TestADownDatabaseIsNotGrownWithoutRoom(t *testing.T) {
	lab := twoServerRescueLab(t, map[string]int64{"node-0": 2 * gibibyte, "node-1": gibibyte / 2})
	cluster := opsCluster(t, lab.mock)
	cluster.Object["status"] = map[string]interface{}{"phase": k8s.ClusterNotEnoughDisk}
	if err := lab.mock.UpdateCRD(context.Background(), k8s.CNPGClusterGVR, testOpsDBNS, cluster); err != nil {
		t.Fatal(err)
	}
	_ = lab.look()
	lab.wantDisks("5Gi")
	// Noted already, the claims not yet asked: still no room, still not asked.
	noted := k8s.WithDiskRescue(opsCluster(t, lab.mock), "6Gi")
	if err := lab.mock.UpdateCRD(context.Background(), k8s.CNPGClusterGVR, testOpsDBNS, noted); err != nil {
		t.Fatal(err)
	}
	_ = lab.look()
	for _, call := range lab.mock.Calls {
		if strings.HasPrefix(call, "GrowClusterVolumes:") {
			t.Fatalf("asked without room: %s", call)
		}
	}
}
