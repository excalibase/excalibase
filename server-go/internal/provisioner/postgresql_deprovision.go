package provisioner

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// Deprovision tears the project's Kubernetes resources down and returns only
// once their removal is observed. Order matters: the CNPG Cluster goes first
// and is waited out, because deleting the namespace under a live Cluster
// leaves the operator's finalizers wedged on objects that are already gone.
// Every step reports its own error — a submitted delete request is not proof
// that anything was removed.
func (p *PostgreSQLProvisioner) Deprovision(ctx context.Context, namespace, projectID string) error {
	// A retry after the namespace delete began: Kubernetes is removing its
	// contents, and provisioning's rights in it went with its role binding.
	deleting, err := p.client.NamespaceDeleting(ctx, namespace)
	if err != nil {
		return err
	}
	if deleting {
		return p.waitForNamespaceGone(ctx, namespace)
	}
	// A namespace already absent holds nothing to tear down, and calls into it
	// are forbidden because the RoleBinding went with it.
	gone := k8s.NamespaceGone(ctx, p.client, namespace)
	if err := p.teardown(ctx, namespace, projectID); err != nil && !gone {
		return err
	}
	return nil
}

func (p *PostgreSQLProvisioner) teardown(ctx context.Context, namespace, projectID string) error {
	// Stop the tenant watchers first so replication ends cleanly and no
	// surviving pod keeps publishing while the database is torn down.
	if err := p.stopWatchers(ctx, namespace); err != nil {
		return err
	}
	cluster := domain.NewInfraNames(projectID).PostgresCluster()
	if err := p.deleteClusterAndWait(ctx, namespace, cluster); err != nil {
		return err
	}
	if err := p.client.ForceDeleteClusterPods(ctx, namespace, cluster); err != nil {
		return err
	}
	return p.deleteNamespaceAndWait(ctx, namespace)
}
