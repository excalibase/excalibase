package k8s

import (
	"context"
	"encoding/json"
	"fmt"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// FencedInstancesAnnotation is CNPG's fence: the instances it lists, or "*" for
// all, keep their pod while Postgres is stopped. A serverless database asleep in
// the warm pool carries it (EXC-994).
const FencedInstancesAnnotation = "cnpg.io/fencedInstances"

// ClusterFenced reports whether the cluster's fence names any instance. CNPG
// writes the annotation as a JSON list; a value it could not read is not taken
// for a fence, so a broken annotation never hides an unhealthy database.
func ClusterFenced(cluster *unstructured.Unstructured) bool {
	raw := cluster.GetAnnotations()[FencedInstancesAnnotation]
	if raw == "" {
		return false
	}
	var instances []string
	if err := json.Unmarshal([]byte(raw), &instances); err != nil {
		return false
	}
	return len(instances) > 0
}

// ClusterAsleep reports whether the cluster runs no Postgres on purpose: it is
// hibernated (a paused or cold project) or fenced (a warm one). An asleep cluster
// reports no ready instance while its phase stays healthy; it is not unhealthy.
func ClusterAsleep(cluster *unstructured.Unstructured) bool {
	return cluster.GetAnnotations()["cnpg.io/hibernation"] == "on" || ClusterFenced(cluster)
}

// ClusterAsleepNamed reads the project's cluster and reports whether it is
// asleep. A cluster that cannot be read is an error, never a guess.
func ClusterAsleepNamed(ctx context.Context, client KubeClient, namespace string, names domain.InfraNames) (bool, error) {
	cluster, err := client.GetCRD(ctx, CNPGClusterGVR, namespace, names.PostgresCluster())
	if err != nil {
		return false, fmt.Errorf("get cluster for sleep state: %w", err)
	}
	return ClusterAsleep(cluster), nil
}
