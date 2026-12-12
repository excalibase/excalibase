package warmpool

import (
	"errors"
	"fmt"

	"k8s.io/apimachinery/pkg/util/validation"
)

// ErrInvalidDisk refuses a disk or target that does not name real Kubernetes objects.
var ErrInvalidDisk = errors.New("warmpool: invalid disk")

// DiskID names a database's data disk: its PersistentVolumeClaim, which lives in the
// project's namespace beside the CNPG Cluster.
type DiskID struct {
	Namespace string
	PVC       string
}

// Key is the disk's name in the lease table.
func (d DiskID) Key() string { return d.Namespace + "/" + d.PVC }

// Validate refuses names Kubernetes would refuse, so a lease key is never ambiguous.
func (d DiskID) Validate() error {
	if errs := validation.IsDNS1123Label(d.Namespace); len(errs) > 0 {
		return fmt.Errorf("%w: namespace %q", ErrInvalidDisk, d.Namespace)
	}
	if errs := validation.IsDNS1123Subdomain(d.PVC); len(errs) > 0 {
		return fmt.Errorf("%w: claim %q", ErrInvalidDisk, d.PVC)
	}
	return nil
}
