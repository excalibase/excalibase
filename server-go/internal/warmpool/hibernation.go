package warmpool

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// hibernationAnnotation is CNPG's hibernation switch: "on" removes the pods and keeps the disks.
const hibernationAnnotation = "cnpg.io/hibernation"

// LeaseTaker takes and releases disk leases (Fence).
type LeaseTaker interface {
	Take(ctx context.Context, disk DiskID, holder string) (Lease, error)
	Release(ctx context.Context, lease Lease) error
}

// Hibernation flips CNPG hibernation on a database the warm pool manages: a
// user's pause or resume takes the disk's lease and writes through the Writer,
// so it can neither race a sleep or wake in flight nor land after a later
// holder's work (review of PR 1001). It exists only while the pool's flag is on.
type Hibernation struct {
	leases LeaseTaker
	writer *Writer
	holder string
}

// NewHibernation returns the leased hibernation switch.
func NewHibernation(leases LeaseTaker, writer *Writer, holder string) (*Hibernation, error) {
	if leases == nil || writer == nil || holder == "" {
		return nil, errors.New("warmpool: leased hibernation needs leases, a writer and a holder name")
	}
	return &Hibernation{leases: leases, writer: writer, holder: holder}, nil
}

// Manages reports whether the pool has written the Cluster: it carries a lease token.
func (h *Hibernation) Manages(cluster *unstructured.Unstructured) bool {
	_, written := cluster.GetAnnotations()[LeaseTokenAnnotation]
	return written
}

// SetHibernation sets the Cluster's hibernation to value ("on" or "off") under
// the lease of its primary's disk. A disk the pool holds right now refuses it
// with storage.ErrWarmDiskLeased; the caller tries again later.
func (h *Hibernation) SetHibernation(ctx context.Context, cluster *unstructured.Unstructured, value string) (err error) {
	disk := ClusterDisk(cluster)
	lease, err := h.leases.Take(ctx, disk, h.holder)
	if err != nil {
		return fmt.Errorf("hibernation=%s on %s: %w", value, cluster.GetName(), err)
	}
	defer func() { err = h.release(ctx, lease, err) }()
	return h.writer.UpdateCluster(ctx, lease, cluster.GetName(), func(obj *unstructured.Unstructured) error {
		obj.SetAnnotations(withAnnotation(obj.GetAnnotations(), hibernationAnnotation, value))
		return nil
	})
}

// release gives the lease back after a flip whose outcome is written. A flip
// that landed stays reported as landed when only the release fails: the lease
// lapses on its own, and a reported failure would make Pause hand the nightly
// backup back to a hibernated database (review of PR 1001, round 3).
func (h *Hibernation) release(ctx context.Context, lease Lease, written error) error {
	releaseErr := h.leases.Release(context.WithoutCancel(ctx), lease)
	if releaseErr == nil {
		return written
	}
	releaseErr = fmt.Errorf("release the lease on %s: %w", lease.Disk.Key(), releaseErr)
	if written != nil {
		return errors.Join(written, releaseErr)
	}
	log.Printf("WARN: serverless warm pool: hibernation flip landed, the lease lapses on its own: %v", releaseErr)
	return nil
}

// ClusterDisk is the data disk of the Cluster's primary: its claim has the
// pod's name, <cluster>-1 until CNPG reports another primary.
func ClusterDisk(cluster *unstructured.Unstructured) DiskID {
	pod := cluster.GetName() + "-1"
	if primary, _, _ := unstructured.NestedString(cluster.Object, "status", "currentPrimary"); primary != "" {
		pod = primary
	}
	return DiskID{Namespace: cluster.GetNamespace(), PVC: pod}
}

// withAnnotation is a copy of annotations with key set to value.
func withAnnotation(annotations map[string]string, key, value string) map[string]string {
	out := make(map[string]string, len(annotations)+1)
	maps.Copy(out, annotations)
	out[key] = value
	return out
}
