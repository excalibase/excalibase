package service

import (
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// guardRoomSafety is the free room a volume with room is never filled into (EXC-1260).
const (
	guardRoomSafety = config.DiskSafetyRoom
	// guardRoomWarning is the room above the safety room at which staff hear that the platform's files
	// are filling a volume.
	guardRoomWarning = guardGiB / 2
	staffLogsMetric  = "database.disk.logs"
)

// roomReadCommand is diskReadCommand with one more line: the KiB the database's own files take.
var roomReadCommand = []string{"sh", "-c", diskReadCommand[2] + " && " + postgresDataSize}

// roomReading is one look at a volume with room.
type roomReading struct{ data, free, waiting int64 }

func parseRoomReading(output string) (roomReading, error) {
	lines := strings.Split(strings.TrimSpace(output), "\n")
	if len(lines) <= diskReadLines {
		return roomReading{}, unreadableReading(output)
	}
	last := len(lines) - 1
	dataKiB, err := strconv.ParseInt(strings.TrimSpace(lines[last]), 10, 64)
	if err != nil {
		return roomReading{}, unreadableReading(output)
	}
	volume, err := parseDiskSpace(strings.Join(lines[:last], "\n"))
	if err != nil {
		return roomReading{}, err
	}
	free, err := k8s.ParseDiskFree(strings.Join(lines[:last-2], "\n"))
	if err != nil {
		return roomReading{}, err
	}
	return roomReading{data: dataKiB * kibibyte, free: free.AvailableBytes, waiting: volume.waiting}, nil
}

// space says when a database with room is held: its own data passes the plan's disk, or the volume is
// down to the safety room. Both are expressed as the free room of a disk of the plan's size, so that one
// set of marks, counts and waits serves every database.
//
// Under the plan's size, a volume that is running out is filled by the platform's own files (logs): the
// hold is then ours, and staff hear of it before it happens.
//
// line is the size a cleaned-up database's files may reach though it is over the plan's disk; zero
// for none. ours is a hold our files caused: it ends with the room, and waits for no margin under the
// plan's size, which is asked only of a hold the data itself caused.
func (r roomReading) space(planDisk, line int64, ours bool) diskSpace {
	mark := readOnlyMark(planDisk)
	byData, byRoom := max(planDisk, line)-r.data, r.free-guardRoomSafety
	dataRoom := byData
	if ours && byData >= 0 {
		dataRoom += liftMargin(planDisk)
	}
	space := diskSpace{roomCaused: byData >= 0, size: planDisk, data: r.data, volumeRoom: byRoom, available: max(0, min(dataRoom, byRoom)+mark), waiting: r.waiting}
	switch {
	case byData < 0:
		space.waiting = 0
	case byRoom < 0 && r.data <= planDisk:
		space.platform = true
	}
	space.platformLow = r.data <= planDisk && byRoom < guardRoomWarning
	return space
}

// planDiskOfRoom is the plan disk of a cluster whose volume has room.
func planDiskOfRoom(cluster *unstructured.Unstructured) (int64, bool) {
	if !k8s.HasDiskRoom(cluster) {
		return 0, false
	}
	plan, err := k8s.ClusterPlanDisk(cluster)
	if err != nil {
		return 0, false
	}
	return plan.Value(), true
}
