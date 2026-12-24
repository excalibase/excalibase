package k8s

import (
	"context"
	"fmt"
	"log"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// recordedDisks says which of the record's databases a room read counts.
type recordedDisks bool

const (
	// everyRecorded counts all of them: the early answer a request gets.
	everyRecorded recordedDisks = false
	// writtenOnly leaves out those with neither a cluster nor a claim: the read made while the budget is held,
	// right before a cluster is written. Creates admitted together then take the room in the order written.
	writtenOnly recordedDisks = true
)

// writtenDisks is asked without the databases nothing has been made of yet. It asks for one cluster per
// database being built, never one per project.
func (c *Client) writtenDisks(ctx context.Context, asked []AskedDisk, held map[string][]*corev1.PersistentVolumeClaim) ([]AskedDisk, error) {
	var written []AskedDisk
	for _, disk := range asked {
		if !disk.Building || len(held[disk.Namespace+"/"+disk.Cluster]) > 0 {
			written = append(written, disk)
			continue
		}
		gvr, name := CNPGClusterGVR, disk.Cluster
		if mysql, is := strings.CutPrefix(name, "mysql/"); is {
			gvr, name = MOCOClusterGVR, mysql
		}
		_, err := c.dynamicClient.Resource(gvr).Namespace(disk.Namespace).Get(ctx, name, metav1.GetOptions{})
		switch {
		case err == nil:
			written = append(written, disk)
		case !apierrors.IsNotFound(err) && !apierrors.IsForbidden(err):
			// Forbidden: a namespace provisioning is not bound in yet holds no cluster.
			return nil, fmt.Errorf("read cluster %s/%s: %w", disk.Namespace, name, err)
		}
	}
	return written, nil
}

// requireNewClusterRoom refuses a new database that no longer finds a server with room for each copy. Called
// while the storage budget is held, so two creates cannot both take the last room (EXC-1198).
func (c *Client) requireNewClusterRoom(ctx context.Context, cluster *unstructured.Unstructured, class string, copies, total int64) error {
	if !IsForNewDatabase(ctx) {
		return nil
	}
	copies = max(copies, 1)
	room, err := c.nodeVolumeRoom(ctx, class, writtenOnly)
	if err != nil || room == nil {
		return err
	}
	usable, err := c.serversForDatabases(ctx)
	if err != nil {
		return err
	}
	roomy := int64(0)
	for node, free := range room {
		if usable[node] && free >= total/copies {
			roomy++
		}
	}
	if roomy < copies {
		log.Printf("INFO: database %s/%s refused: %d of %d copies find room", cluster.GetNamespace(), cluster.GetName(), roomy, copies)
		return ErrNoVolumeRoom
	}
	return nil
}
