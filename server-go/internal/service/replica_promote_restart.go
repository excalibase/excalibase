package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// restartingDatabase are the words of a database that is going down or coming up, or whose container is being
// replaced. psql 14 and later words a missing or refusing socket as: connection to server on socket "...PGSQL.5432"
// failed: No such file or directory (or Connection refused). The platform's own login check meeting the same
// restart over the network says ErrDatabaseUnavailable, matched with errors.Is.
var restartingDatabase = []string{
	"the database system is",
	`.s.PGSQL.5432" failed: No such file or directory`,
	`.s.PGSQL.5432" failed: Connection refused`,
	"container not found",
}

func isRestarting(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrDatabaseUnavailable) {
		return true
	}
	for _, words := range restartingDatabase {
		if strings.Contains(err.Error(), words) {
			return true
		}
	}
	return false
}

// afterRestart runs a step of the promotion on the promoted database, and runs it again while the database is
// restarting. CloudNativePG restarts the instance once more after the cluster is switched off replica mode, and it
// can do so just after the database first reports it left recovery. Every step may run again, so a retry is safe.
func (s *ProvisioningService) afterRestart(ctx context.Context, what string, step func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, replicaPromoteWait)
	defer cancel()
	for {
		err := step(ctx)
		if !isRestarting(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s: the database kept restarting until the wait ended: %w", what, errors.Join(ctx.Err(), err))
		case <-time.After(replicaPromotePoll):
		}
	}
}

// clusterHealthy is CloudNativePG saying the cluster is settled on the spec as it stands now: the operator has
// observed the current generation (its Ready condition carries the generation it was set for), the phase is healthy
// and every instance is ready. A replica cluster already reads healthy when its switch is written, so health alone
// can be the state from before the operator saw the change.
func clusterHealthy(cluster *unstructured.Unstructured) bool {
	phase, _, _ := unstructured.NestedString(cluster.Object, cnpgStatusField, statusPhaseField)
	ready, _, _ := unstructured.NestedInt64(cluster.Object, cnpgStatusField, "readyInstances")
	instances, found, _ := unstructured.NestedInt64(cluster.Object, "spec", cnpgInstancesField)
	return phase == healthyClusterPhase && ready > 0 && (!found || ready == instances) && readyObserved(cluster)
}

// readyObserved is whether the Ready condition was set for the generation the cluster has now.
func readyObserved(cluster *unstructured.Unstructured) bool {
	conditions, _, _ := unstructured.NestedSlice(cluster.Object, cnpgStatusField, "conditions")
	for _, entry := range conditions {
		condition, ok := entry.(map[string]interface{})
		if !ok || condition["type"] != "Ready" {
			continue
		}
		observed, _ := condition["observedGeneration"].(int64)
		return condition["status"] == "True" && observed == cluster.GetGeneration()
	}
	return false
}

// healthyClusterPhase is the phase CloudNativePG reports for a cluster with nothing left to do.
const healthyClusterPhase = "Cluster in healthy state"

// statusPhaseField is where a Kubernetes object reports its phase.
const statusPhaseField = "phase"

// awaitHealthy waits until the promoted cluster is settled. Switching replica mode off makes CloudNativePG restart
// the instance, and a database that has just left recovery can still be about to go down: the steps after it
// (new passwords, the first backup) would meet that restart half way, and a backup that fails there is never
// taken again. A cluster that cannot be read is not settled.
func (s *ProvisioningService) awaitHealthy(ctx context.Context, replica *domain.DatabaseInstance) error {
	ctx, cancel := context.WithTimeout(ctx, replicaPromoteWait)
	defer cancel()
	for {
		cluster, err := s.k8sClient.GetCRD(ctx, k8s.CNPGClusterGVR, replica.Namespace, replica.Infra.PostgresCluster())
		if err == nil && clusterHealthy(cluster) {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the promoted cluster did not settle before the wait ended: %w", errors.Join(ctx.Err(), err))
		case <-time.After(replicaPromotePoll):
		}
	}
}
