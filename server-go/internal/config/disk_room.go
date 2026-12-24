package config

import (
	"fmt"

	"k8s.io/apimachinery/pkg/api/resource"
)

// A database's volume is its plan's disk plus room for what the database writes for itself:
// logs waiting to be uploaded, logs kept for replicas and change readers, and a part left free
// so that it is never full (EXC-1260). The customer sees and pays the plan's disk.
var diskRoomSteps = []struct{ upTo, room string }{
	// Measured on staging: a 5GB import with today's log settings peaked at 1.5GiB of log.
	{upTo: "10Gi", room: "3Gi"},
	{upTo: "100Gi", room: "10Gi"},
}

const largestDiskRoom = "30Gi"

// DiskRoom is the room added to a disk of planSize.
func DiskRoom(planSize string) (resource.Quantity, error) {
	plan, err := resource.ParseQuantity(planSize)
	if err != nil {
		return resource.Quantity{}, fmt.Errorf("disk size %q: %w", planSize, err)
	}
	for _, step := range diskRoomSteps {
		if plan.Cmp(resource.MustParse(step.upTo)) <= 0 {
			return resource.MustParse(step.room), nil
		}
	}
	return resource.MustParse(largestDiskRoom), nil
}
