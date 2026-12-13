package warmpool

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/excalibase/provisioning-poc/internal/logsafe"
	"maps"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/k8s"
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
	waker  Waker
	// woken records a wake that skipped the waker; nil records nothing.
	woken func(ctx context.Context, db Database) error
}

// Waker wakes a database asleep in the pool for a user's resume (Pool), which
// restarts the watchers itself.
type Waker interface {
	WakeOnResume(ctx context.Context, db Database) error
}

// NewHibernation returns the leased hibernation switch; a resume of a database
// asleep in the pool goes to waker.
func NewHibernation(leases LeaseTaker, writer *Writer, holder string, waker Waker) (*Hibernation, error) {
	if leases == nil || writer == nil || holder == "" || waker == nil {
		return nil, errors.New("warmpool: leased hibernation needs leases, a writer, a holder name and a waker")
	}
	return &Hibernation{leases: leases, writer: writer, holder: holder, waker: waker}, nil
}

// Manages reports whether the Cluster is the pool's: it is serverless, or the
// pool has written it (it carries a lease token).
func (h *Hibernation) Manages(cluster *unstructured.Unstructured) bool {
	_, written := cluster.GetAnnotations()[LeaseTokenAnnotation]
	return written || cluster.GetLabels()[k8s.ServerlessLabel] == "true"
}

// Wake brings a database asleep in the pool back through the pool's own wake.
// A Cluster that does not describe the database fully is refused, never guessed.
func (h *Hibernation) Wake(ctx context.Context, cluster *unstructured.Unstructured) error {
	db, err := databaseOf(cluster)
	if err != nil {
		return fmt.Errorf("wake %s: %w", cluster.GetName(), err)
	}
	if err := h.waker.WakeOnResume(ctx, db); err != nil {
		return err
	}
	if h.woken != nil {
		// The database serves; a route left saying asleep would bill it as asleep.
		// The sleep pass gives the port back and settles the route either way.
		if err := h.woken(ctx, db); err != nil {
			log.Printf("WARN: serverless: record the wake of %s: %v", logsafe.Value(db.ProjectID), err)
		}
	}
	return nil
}

// OnWoken sets what runs after a wake that did not come through the waker
// (a user's resume, a switch to always-on).
func (h *Hibernation) OnWoken(record func(ctx context.Context, db Database) error) {
	h.woken = record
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

// PoolAnnotations are the annotations the pool keeps on a Cluster it manages. A
// re-apply of the Cluster carries them over (EXC-995).
func (h *Hibernation) PoolAnnotations() []string {
	return []string{k8s.FencedInstancesAnnotation, hibernationAnnotation, LeaseTokenAnnotation, ProjectAnnotation, AsleepSinceAnnotation}
}
