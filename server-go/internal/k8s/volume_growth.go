package k8s

import (
	"context"
	"errors"
	"log"
	"slices"

	corev1 "k8s.io/api/core/v1"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// Every disk that grows, a database's or an app's, grows on the server its volume is on, and only if that
// server has the room. The driver accepts any size and fails at mount, leaving the workload unable to start,
// so the room is asked here first (EXC-1191, EXC-1193).

// ErrNoVolumeRoom refuses a bigger disk a server holding it cannot take.
var ErrNoVolumeRoom = errors.New(domain.MsgNoRoomToGrow)

// VolumeShort names, in order, the servers among hosts whose room cannot take need more bytes.
func VolumeShort(room map[string]int64, hosts map[string]bool, need int64) []string {
	var short []string
	for node := range hosts {
		if need > 0 && room[node] < need {
			short = append(short, node)
		}
	}
	slices.Sort(short)
	return short
}

// requireClaimGrowth refuses growing claim by need bytes unless the server its volume is on has them. A claim
// not placed on a server yet, or storage with no per-server report, has nothing to check.
func (c *Client) requireClaimGrowth(ctx context.Context, claim *corev1.PersistentVolumeClaim, class string, need int64) error {
	node := claim.Annotations[selectedNodeAnnotation]
	if node == "" {
		return nil
	}
	room, err := c.NodeVolumeRoom(ctx, class)
	if err != nil || room == nil {
		return err
	}
	if len(VolumeShort(room, map[string]bool{node: true}, need)) > 0 {
		log.Printf("INFO: growing volume %s/%s by %d bytes refused: no room on %s", claim.Namespace, claim.Name, need, node)
		return ErrNoVolumeRoom
	}
	return nil
}
