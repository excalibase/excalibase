package main

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/warmpool"
	"k8s.io/client-go/kubernetes"
)

// warmDiskLeaseTTL bounds how long a stalled holder keeps a disk: long enough
// for one wake or sleep step, short enough that a crash frees the disk soon.
const warmDiskLeaseTTL = 30 * time.Second

// errWarmPoolNeeds is what the boot says when the warm pool's collaborators are missing.
var errWarmPoolNeeds = errors.New("serverless warm pool: the platform store must keep disk leases and the Kubernetes client must read claims and pods")

// warmPoolParts are the disk-safety pieces the warm pool acts through (EXC-994).
type warmPoolParts struct {
	fence    *warmpool.Fence
	attacher warmpool.Attacher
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
	return &warmPoolParts{fence: fence, attacher: attacher}, nil
}

// wireWarmPool builds the warm pool's parts when it is wanted; a missing part stops the boot.
// The pool itself lands next (EXC-994 part B): on, the boot only proves its fence can be built.
func wireWarmPool(cfg config.AppConfig, sqlStore storage.PlatformStore, kube k8s.KubeClient) {
	leases, _ := sqlStore.(storage.WarmDiskLeaseStore)
	parts, err := buildWarmPool(cfg, leases, kube)
	if err != nil {
		log.Fatal(err)
	}
	if parts != nil {
		log.Print("serverless warm pool: disk fence and local-disk attacher ready, no pool runs yet")
	}
}
