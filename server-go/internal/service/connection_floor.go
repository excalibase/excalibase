package service

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// connectionFloor is the fewest max_connections a cluster made from, or
// following, the named one may run: the source's own. Postgres refuses to
// recover or replicate into fewer. A source that cannot be read (the project
// is gone, the API is down) is Postgres's own 100, which no plan has exceeded:
// guessing low would be the one wrong answer.
func connectionFloor(ctx context.Context, client k8s.KubeClient, namespace, cluster string) int {
	live, err := client.GetCRD(ctx, k8s.CNPGClusterGVR, namespace, cluster)
	if err != nil || live == nil {
		return config.DefaultMaxConnections
	}
	return k8s.ClusterConnectionLimit(live)
}
