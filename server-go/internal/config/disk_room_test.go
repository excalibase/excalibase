package config

import "testing"

func TestDiskRoomByPlanSize(t *testing.T) {
	for plan, want := range map[string]string{
		"5Gi": "3Gi", "10Gi": "3Gi", "11Gi": "10Gi", "50Gi": "10Gi", "100Gi": "10Gi", "500Gi": "30Gi", "2Ti": "30Gi",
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
