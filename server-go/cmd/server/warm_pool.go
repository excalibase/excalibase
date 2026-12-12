package main

import (
	"context"
	"errors"
	"log"
	"os"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/warmpool"
	"k8s.io/client-go/kubernetes"
)

// warmDiskLeaseTTL bounds how long a stalled holder keeps a disk: long enough
// for one wake or sleep step, short enough that a crash frees the disk soon.
const warmDiskLeaseTTL = 30 * time.Second

// errWarmPoolNeeds is what the boot says when the warm pool's collaborators are missing.
var errWarmPoolNeeds = errors.New("serverless warm pool: the platform store must keep disk leases and the Kubernetes client must read claims and pods")

// warmPoolParts are the disk-safety pieces the warm pool acts through (EXC-994),
// and the leased hibernation switch a pause or resume of a pooled database uses.
type warmPoolParts struct {
	fence       *warmpool.Fence
	attacher    warmpool.Attacher
	hibernation *warmpool.Hibernation
}

// warmPoolWanted: only a Kubernetes install with the flag on.
func warmPoolWanted(cfg config.AppConfig) bool {
	return cfg.ProvisionerMode == string(domain.ModeK8s) &&
		features.Enabled(context.Background(), cfg.Features(), features.ServerlessWarmPool)
}

// buildWarmPool returns nil while the pool is not wanted. Wanted, a missing
// collaborator refuses the boot rather than run a pool without its fence.
func buildWarmPool(cfg config.AppConfig, leases storage.WarmDiskLeaseStore, kube k8s.KubeClient) (*warmPoolParts, error) {
	if !warmPoolWanted(cfg) {
		return nil, nil
	}
	reader, reads := kube.(interface{ Clientset() kubernetes.Interface })
	if leases == nil || !reads {
		return nil, errWarmPoolNeeds
	}
	fence, err := warmpool.NewFence(leases, warmDiskLeaseTTL)
	if err != nil {
		return nil, err
	}
	attacher, err := warmpool.NewLocalDisk(warmpool.NewKubeDiskInspector(reader.Clientset()), fence)
	if err != nil {
		return nil, err
	}
	writer, err := warmpool.NewWriter(fence, kube, warmpool.NewKubePods(reader.Clientset()))
	if err != nil {
		return nil, err
	}
	holder, err := os.Hostname()
	if err != nil || holder == "" {
		return nil, errors.New("serverless warm pool: this replica has no hostname to hold disk leases under")
	}
	hibernation, err := warmpool.NewHibernation(fence, writer, holder)
	if err != nil {
		return nil, err
	}
	return &warmPoolParts{fence: fence, attacher: attacher, hibernation: hibernation}, nil
}

// gateHibernation hands the Postgres provisioner the leased hibernation switch,
// so a pause or resume of a pooled database cannot race the pool.
func gateHibernation(factory *provisioner.Factory, gate provisioner.WarmPoolGate) error {
	postgres, found := factory.Get(domain.PostgreSQL)
	gated, gateable := postgres.(interface {
		SetWarmPoolGate(provisioner.WarmPoolGate)
	})
	if !found || !gateable {
		return errors.New("serverless warm pool: no Kubernetes Postgres provisioner to route pause and resume through the pool")
	}
	gated.SetWarmPoolGate(gate)
	return nil
}

// wireWarmPool builds the warm pool's parts when it is wanted; a missing part stops the boot.
// The pool itself lands next (EXC-994 part B): on, the boot only proves its fence can be built.
func wireWarmPool(cfg config.AppConfig, sqlStore storage.PlatformStore, kube k8s.KubeClient, factory *provisioner.Factory) {
	leases, _ := sqlStore.(storage.WarmDiskLeaseStore)
	parts, err := buildWarmPool(cfg, leases, kube)
	if err != nil {
		log.Fatal(err)
	}
	if parts == nil {
		return
	}
	if err := gateHibernation(factory, parts.hibernation); err != nil {
		log.Fatal(err)
	}
	log.Print("serverless warm pool: disk fence, local-disk attacher and leased pause/resume ready, no pool runs yet")
}
