package service

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/dbscript"
)

// podPsql runs script in psql on the pod and succeeds only when the script reached its end.
func (s *ProvisioningService) podPsql(ctx context.Context, namespace, pod string, cmd []string, script string) (string, error) {
	return dbscript.Psql(ctx, script, func(ctx context.Context, script string) (string, error) {
		return s.k8sClient.ExecInPodStdin(ctx, namespace, pod, postgresContainer, cmd, script)
	})
}

// containerPsql is podPsql on the single host.
func (s *ProvisioningService) containerPsql(ctx context.Context, container string, cmd []string, script string) (string, error) {
	return dbscript.Psql(ctx, script, func(ctx context.Context, script string) (string, error) {
		return s.dockerClient.ExecInContainerStdin(ctx, container, cmd, script)
	})
}
