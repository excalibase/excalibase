package config

import (
	"testing"

	"k8s.io/apimachinery/pkg/api/resource"
)

func TestDiskRoomByPlanSize(t *testing.T) {
	for plan, want := range map[string]string{
		"5Gi": "3Gi", "10Gi": "3Gi", "11Gi": "9Gi", "50Gi": "10Gi", "100Gi": "12Gi", "500Gi": "45Gi", "2Ti": "93Gi",
	} {
		room, err := DiskRoom(plan)
		if err != nil || room.String() != want {
			t.Errorf("DiskRoom(%s) = %s, %v; want %s", plan, room.String(), err, want)
		}
	}
	if _, err := DiskRoom("plenty"); err == nil {
		t.Error("an unreadable size was accepted")
	}
}

// usableOf is what a volume gives to files.
func usableOf(volume int64) int64 {
	if volume <= 10<<30 {
		return volume / 1000 * 965
	}
	return volume / 1000 * 970
}

// The sum every plan must keep: of the volume's usable part there is room for the plan's whole disk,
// the logs and a part never filled; and a change reader that stopped cannot take all the log room.
func TestEveryPlansVolumeHoldsItsDiskTheLogsAndTheSafetyRoom(t *testing.T) {
	const gib = 1 << 30
	for tier, plan := range tiers {
		for _, size := range []string{plan.StorageSize, plan.MaxStorageSize} {
			disk := resource.MustParse(size)
			room, err := DiskRoom(size)
			if err != nil {
				t.Fatal(err)
			}
			logRoom := DiskLogRoom(disk.Value())
			usable := usableOf(disk.Value() + room.Value())
			if usable < disk.Value()+logRoom+gib {
				t.Errorf("%s %s: %d usable, want at least %d", tier, size, usable, disk.Value()+logRoom+gib)
			}
		}
		capMB, err := plan.SlotWALKeepSize()
		if err != nil {
			t.Fatal(err)
		}
		slot := resource.MustParse(capMB[:len(capMB)-2] + "Mi")
		disk := resource.MustParse(plan.StorageSize)
		if slot.Value() > DiskLogRoom(disk.Value())*3/4 {
			t.Errorf("%s: a slot keeps %s of a log room of %d", tier, capMB, DiskLogRoom(disk.Value()))
		}
	}
}
