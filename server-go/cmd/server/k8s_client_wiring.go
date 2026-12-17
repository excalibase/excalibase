package main

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// configureK8sClient gives the client what it needs to know of this install.
func configureK8sClient(client *k8s.Client, cfg config.AppConfig) *k8s.Client {
	return client.WithProjectAccess(k8s.ProjectAccess{
		ClusterRole:    cfg.ProjectNamespaceRole,
		ServiceAccount: cfg.ProvisioningServiceAccount,
		Namespace:      cfg.PodNamespace,
	}).WithMySQL(cfg.MySQLInstalled()).
		WithSSHBastion(cfg.Features().Enabled(context.Background(), features.SSHBastion)).
		WithNodeFailureToleration(cfg.NodeFailureTolerationSeconds)
}
