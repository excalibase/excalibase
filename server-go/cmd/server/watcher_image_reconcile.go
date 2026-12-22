package main

import (
	"context"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	// watcherImageLockID is the advisory lock the watcher image reconcile leads on (EXC-1156).
	watcherImageLockID int64 = 0x7761_7469_6d67_1156
	// watcherImageInterval is how soon a changed WATCHER_IMAGE reaches the first
	// project after a deploy; the reconcile rolls one project at a time.
	watcherImageInterval = 10 * time.Minute
)

// watcherImageReconcileConfig is what the reconcile compares and reads, or
// false where no watcher runs: no image is configured, or this install has
// neither Kubernetes nor a Docker host to read them from.
func watcherImageReconcileConfig(cfg config.AppConfig, kube k8s.KubeClient, docker provisioner.DockerClient) (service.WatcherImageReconcilerConfig, bool) {
	want := provisioner.WatcherImageWant{Row: cfg.WatcherImage, Document: cfg.DocumentDBWatcherImage}
	if want.Row == "" && want.Document == "" {
		return service.WatcherImageReconcilerConfig{}, false
	}
	out := service.WatcherImageReconcilerConfig{Want: want}
	switch {
	case cfg.ProvisionerMode == singleHostMode && docker != nil:
		out.Docker = docker
	case cfg.ProvisionerMode != singleHostMode && kube != nil && cfg.WatcherChartPath != "":
		out.Kube = kube
	default:
		return service.WatcherImageReconcilerConfig{}, false
	}
	return out, true
}

// startWatcherImageReconcile rolls the realtime watchers of running projects
// onto a changed WATCHER_IMAGE or DOCUMENTDB_WATCHER_IMAGE (EXC-1156); one
// replica runs it, one project at a time.
func startWatcherImageReconcile(cfg config.AppConfig, sqlStore storage.PlatformStore, store storage.InstanceStore,
	kube k8s.KubeClient, docker provisioner.DockerClient, provSvc *service.ProvisioningService) func() {
	rc, ok := watcherImageReconcileConfig(cfg, kube, docker)
	if !ok {
		return func() {
			// no watcher image to hold the projects to
		}
	}
	rc.Instances = store
	rc.HoldProject = provSvc.HoldForWatcherRestart
	rc.RestartReplication = provSvc.RestartReplication
	log.Printf("Watcher image reconcile started (every %s)", watcherImageInterval)
	reconciler := service.NewWatcherImageReconciler(rc)
	return reconciler.Start(context.Background(), service.NewLeadership(leaderLock(sqlStore, watcherImageLockID)), watcherImageInterval)
}
