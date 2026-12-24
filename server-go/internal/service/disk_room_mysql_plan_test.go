package service

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// EXC-1260: a plan change asks the servers for what each volume really gains, and the budget for
// that on every copy.
func TestAMySQLPlanStepAsksForWhatTheVolumeGains(t *testing.T) {
	for _, step := range []planStep{{"5Gi", "50Gi", 52}, {"50Gi", "500Gi", 485}, {"50Gi", "50Gi", 0}, {"50Gi", "5Gi", 0}} {
		for _, copies := range []int{1, 3} {
			t.Run(fmt.Sprintf("%s to %s, %d copies", step.from, step.to, copies), func(t *testing.T) {
				step.check(t, copies)
			})
		}
	}
}

type planStep struct {
	from, to string
	gainGiB  int64
}

// madeOn is the cluster of a database made on the plan disk size, with that many copies.
func madeOn(t *testing.T, cluster *unstructured.Unstructured, size string, copies int) *unstructured.Unstructured {
	t.Helper()
	room, err := config.DiskRoom(size)
	if err != nil {
		t.Fatal(err)
	}
	// A database made on the smaller plan has that plan's room, not this cluster's.
	cluster.SetAnnotations(map[string]string{k8s.DiskRoomAnnotation: room.String()})
	made, err := k8s.WithMySQLDisk(cluster, size)
	if err != nil {
		t.Fatal(err)
	}
	made.Object["spec"].(map[string]interface{})["replicas"] = int64(copies)
	return made
}

func (step planStep) check(t *testing.T, copies int) {
	svc, _, mock, inst := setupMySQLGrowTest(t)
	start := madeOn(t, mock.CRDs[inst.Namespace+"/"+k8s.MySQLClusterName(inst.Infra)], step.from, copies)
	grown, err := k8s.WithMySQLDisk(start, step.to)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := k8s.MySQLClusterDisk(start)
	after, _ := k8s.MySQLClusterDisk(grown)
	// A smaller plan keeps the volume, which cannot shrink.
	if after.Cmp(before) < 0 {
		return
	}
	gain := after.Value() - before.Value()
	if gain != step.gainGiB*gibibyte {
		t.Fatalf("the volume gains %d, want %dGi", gain, step.gainGiB)
	}
	rooms := func(each int64) map[string]int64 {
		return map[string]int64{"node-0": each, "node-1": each, "node-2": each}
	}
	mock.VolumeRoom = rooms(gain)
	if err := svc.requireMySQLDiskGrowth(context.Background(), inst, start, step.to); err != nil {
		t.Errorf("room for the gain: %v", err)
	}
	held, _ := k8s.MySQLClusterStorageBytes(start)
	asked, _ := k8s.MySQLClusterStorageBytes(grown)
	if asked-held != int64(copies)*gain {
		t.Errorf("the budget holds %d more, want %d", asked-held, int64(copies)*gain)
	}
	if gain == 0 {
		return
	}
	mock.VolumeRoom = rooms(gain - 1)
	if err := svc.requireMySQLDiskGrowth(context.Background(), inst, start, step.to); !errors.Is(err, ErrDiskRoomShort) {
		t.Errorf("one byte short: %v", err)
	}
}
