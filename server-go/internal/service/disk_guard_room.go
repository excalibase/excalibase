package service

import (
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// guardRoomSafety is the free room a volume with room is never filled into (EXC-1260).
const guardRoomSafety = guardGiB

// roomReadCommand is diskReadCommand with one more line: the KiB the database's own files take,
// temporary files left out.
var roomReadCommand = []string{"sh", "-c",
	diskReadCommand[2] + ` && du -sk --exclude=pgsql_tmp "$PGDATA/base" | cut -f1`}

// parseRoomSpace reads a volume with room. Its database is held when its own data passes the plan's
// disk, or when the volume is down to the safety room. Both are expressed as the free room of a disk of
// the plan's size, so that one set of marks, counts and waits serves every database.
func parseRoomSpace(output string, planDisk int64) (diskSpace, error) {
	lines := strings.Split(strings.TrimSpace(output), "\n")
	if len(lines) <= diskReadLines {
		return diskSpace{}, unreadableReading(output)
	}
	last := len(lines) - 1
	dataKiB, err := strconv.ParseInt(strings.TrimSpace(lines[last]), 10, 64)
	if err != nil {
		return diskSpace{}, unreadableReading(output)
	}
	volume, err := parseDiskSpace(strings.Join(lines[:last], "\n"))
	if err != nil {
		return diskSpace{}, err
	}
	free, err := k8s.ParseDiskFree(strings.Join(lines[:last-2], "\n"))
	if err != nil {
		return diskSpace{}, err
	}
	mark := readOnlyMark(planDisk)
	data := dataKiB * kibibyte
	waiting := volume.waiting
	// Past the plan disk it is the customer's own data, whatever also waits for upload.
	if data > planDisk {
		waiting = 0
	}
	available := min(planDisk-data, free.AvailableBytes-guardRoomSafety) + mark
	return diskSpace{size: planDisk, available: max(0, available), waiting: waiting}, nil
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
