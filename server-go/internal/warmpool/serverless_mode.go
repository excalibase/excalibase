package warmpool

import (
	"context"
	"errors"
	"fmt"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

var (
	// ErrCannotSleep refuses a database the pool cannot keep: its Cluster is not a
	// one-instance one with a size, or does not name its project.
	ErrCannotSleep = errors.New("warmpool: the pool cannot keep this database")
	// ErrNotServerless refuses to put a database to sleep once it is always-on again.
	ErrNotServerless = errors.New("warmpool: the database is not serverless")
	// ErrNeedsOnePodDisk refuses serverless for a database whose disk can be mounted by two pods.
	ErrNeedsOnePodDisk = errors.New("warmpool: only a database created as serverless can be switched to it: its disk is not ReadWriteOncePod")
	// ErrAsleep refuses taking a sleeping database off the pool: it is woken first.
	ErrAsleep = errors.New("warmpool: the database is asleep")
)

// CanSleep reports whether the pool could keep the project's Cluster: the same
// reading the sleep pass makes of it, so a database that passes here is one the
// pass lists. It also needs a ReadWriteOncePod disk: two pods must never be able
// to mount one disk, and a claim made ReadWriteOnce cannot be changed.
func (h *Hibernation) CanSleep(cluster *unstructured.Unstructured, projectID string) error {
	if _, err := serverlessDatabase(ServerlessProject{ProjectID: projectID, Namespace: cluster.GetNamespace(), Cluster: cluster.GetName()}, cluster); err != nil {
		return fmt.Errorf("%w: %v", ErrCannotSleep, err)
	}
	if !k8s.HasOnePodClaims(cluster) {
		return ErrNeedsOnePodDisk
	}
	return nil
}

// SetServerless puts the Cluster's serverless label on or off under the lease of
// its disk, the lease a sleep and a wake hold: it is refused with
// storage.ErrWarmDiskLeased while one runs, and the Cluster is read again under
// the lease, so a database that went to sleep meanwhile is refused (ErrAsleep)
// rather than left fenced with no label to wake it by. On, the Cluster must be
// one the pool can keep.
func (h *Hibernation) SetServerless(ctx context.Context, cluster *unstructured.Unstructured, projectID string, on bool) (err error) {
	disk := ClusterDisk(cluster)
	lease, err := h.leases.Take(ctx, disk, h.holder)
	if err != nil {
		return fmt.Errorf("serverless=%t on %s: %w", on, cluster.GetName(), err)
	}
	defer func() { err = h.release(ctx, lease, err) }()
	return h.writer.UpdateCluster(ctx, lease, cluster.GetName(), func(obj *unstructured.Unstructured) error {
		if on {
			return setServerlessLabel(h, obj, projectID)
		}
		if k8s.ClusterWarmFenced(obj) {
			return fmt.Errorf("%w: wake %s before making it always-on", ErrAsleep, obj.GetName())
		}
		labels := obj.GetLabels()
		delete(labels, k8s.ServerlessLabel)
		obj.SetLabels(labels)
		return nil
	})
}

func setServerlessLabel(h *Hibernation, obj *unstructured.Unstructured, projectID string) error {
	if err := h.CanSleep(obj, projectID); err != nil {
		return err
	}
	if err := k8s.SetServerlessProbes(obj); err != nil {
		return fmt.Errorf("set the one-second probes: %w", err)
	}
	labels := obj.GetLabels()
	if labels == nil {
		labels = map[string]string{}
	}
	labels[k8s.ServerlessLabel] = "true"
	obj.SetLabels(labels)
	return nil
}
