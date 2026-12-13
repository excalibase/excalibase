package warmpool

import (
	"context"
	"errors"
	"fmt"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// ClusterWaker wakes a database asleep in the pool; Hibernation does, and marks its route awake when it lands.
type ClusterWaker interface {
	Wake(ctx context.Context, cluster *unstructured.Unstructured) error
}

// BackupWaker wakes a serverless database that is asleep before a held backup (EXC-944): a sleeping database has
// no running Postgres to dump, and its removal must not take its data without a copy.
type BackupWaker struct {
	clusters ClusterReader
	waker    ClusterWaker
	timeout  time.Duration
}

// NewBackupWaker returns the waker; a wake that lasts longer than timeout is an error.
func NewBackupWaker(clusters ClusterReader, waker ClusterWaker, timeout time.Duration) (*BackupWaker, error) {
	if clusters == nil || waker == nil || timeout <= 0 {
		return nil, errors.New("warmpool: waking for a backup needs clusters, a waker and a time bound")
	}
	return &BackupWaker{clusters: clusters, waker: waker, timeout: timeout}, nil
}

// WakeCluster wakes the database of the Cluster when the pool put it to sleep, and returns once Postgres serves.
// An awake database, and one that is not the pool's (a paused one), is left as it is. A Cluster that cannot be read
// is an error: a sleep is never assumed away.
func (b *BackupWaker) WakeCluster(ctx context.Context, namespace, name string) error {
	cluster, err := b.clusters.GetCRD(ctx, k8s.CNPGClusterGVR, namespace, name)
	if err != nil {
		return fmt.Errorf("read the cluster %s/%s to see whether it sleeps: %w", namespace, name, err)
	}
	if !k8s.ClusterWarmFenced(cluster) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, b.timeout)
	defer cancel()
	if err := b.waker.Wake(ctx, cluster); err != nil {
		return fmt.Errorf("wake %s/%s: %w", namespace, name, err)
	}
	return nil
}
