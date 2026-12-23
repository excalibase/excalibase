package main

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storagebudget"
)

// configureK8sClient gives the client what it needs to know of this install.
func configureK8sClient(client *k8s.Client, cfg config.AppConfig) *k8s.Client {
	return client.WithProjectAccess(k8s.ProjectAccess{
		ClusterRole:    cfg.ProjectNamespaceRole,
		ServiceAccount: cfg.ProvisioningServiceAccount,
		Namespace:      cfg.PodNamespace,
	}).WithMySQL(cfg.MySQLInstalled()).
		WithSSHBastion(cfg.Features().Enabled(context.Background(), features.SSHBastion)).
		WithNodeFailureToleration(cfg.NodeFailureTolerationSeconds).
		WithNodeVolumeRoom(nodeVolumeRoomNamespace(cfg))
}

// nodeVolumeRoomNamespace is where each server's volume room is read, only where the platform's storage is LVM (EXC-1056).
func nodeVolumeRoomNamespace(cfg config.AppConfig) string {
	if cfg.StorageLVMVolumeGroup == "" {
		return ""
	}
	return cfg.StorageLVMNamespace
}

// holdRoomToRecords has the room check count what the platform's record asks of the servers' disks, which
// is known before any claim is made or patched (EXC-1191).
func holdRoomToRecords(client k8s.KubeClient, source k8s.AskedDisks) {
	if recording, ok := client.(interface{ SetAskedDisks(k8s.AskedDisks) }); ok {
		recording.SetAskedDisks(source)
	}
}

// wireDiskRoom holds the database service to the platform's storage budget and the servers' room.
func wireDiskRoom(provSvc *service.ProvisioningService, client k8s.KubeClient, budget *storagebudget.Budget) {
	provSvc.SetStorageBudget(budget)
	holdRoomToRecords(client, provSvc.AskedDisks)
}
