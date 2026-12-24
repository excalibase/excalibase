package config

import (
	"fmt"

	"k8s.io/apimachinery/pkg/api/resource"
)

// A database's volume is its plan's disk plus room for what the database writes for itself: logs
// waiting to be uploaded or kept for replicas and change readers, and a part that is never filled
// (EXC-1260). The customer sees and pays the plan's disk.
const (
	gibibyte = int64(1) << 30
	// DiskSafetyRoom is the free room a volume is never filled into.
	DiskSafetyRoom = gibibyte
	// What a file system leaves of a volume for files, per thousand: a volume up to 10 GiB gives a
	// little less.
	smallVolumeUsable = 965
	largeVolumeUsable = 970
	smallVolume       = 10 * gibibyte
)

var diskLogRooms = []struct{ upTo, room int64 }{
	// Measured: a 5GB import with today's log settings peaked at 1.55GiB of log.
	{upTo: 10 * gibibyte, room: gibibyte * 3 / 2},
	{upTo: 100 * gibibyte, room: 7 * gibibyte},
}

const largestDiskLogRoom = 27 * gibibyte

// DiskLogRoom is the part of the room for logs, for a disk of planBytes.
func DiskLogRoom(planBytes int64) int64 {
	for _, step := range diskLogRooms {
		if planBytes <= step.upTo {
			return step.room
		}
	}
	return largestDiskLogRoom
}

// DiskRoom is the room added to a disk of planSize: enough that the volume's usable part holds the
// plan's disk, the logs and the safety room, in whole GiB.
func DiskRoom(planSize string) (resource.Quantity, error) {
	plan, err := resource.ParseQuantity(planSize)
	if err != nil {
		return resource.Quantity{}, fmt.Errorf("disk size %q: %w", planSize, err)
	}
	usable := plan.Value() + DiskLogRoom(plan.Value()) + DiskSafetyRoom
	volume := volumeGiB(usable, smallVolumeUsable)
	if volume*gibibyte > smallVolume {
		volume = max(volumeGiB(usable, largeVolumeUsable), smallVolume/gibibyte+1)
	}
	return *resource.NewQuantity(volume*gibibyte-plan.Value(), resource.BinarySI), nil
}

// volumeGiB is the whole GiB a volume needs to give usable bytes to files.
func volumeGiB(usable, perThousand int64) int64 {
	return (usable*1000 + perThousand*gibibyte - 1) / (perThousand * gibibyte)
}
