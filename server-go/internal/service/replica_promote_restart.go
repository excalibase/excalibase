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

// clusterHealthy is CloudNativePG saying the cluster is settled: the phase is healthy and every instance is ready.
func clusterHealthy(cluster *unstructured.Unstructured) bool {
	phase, _, _ := unstructured.NestedString(cluster.Object, cnpgStatusField, statusPhaseField)
	ready, _, _ := unstructured.NestedInt64(cluster.Object, cnpgStatusField, "readyInstances")
	instances, found, _ := unstructured.NestedInt64(cluster.Object, "spec", cnpgInstancesField)
	return phase == healthyClusterPhase && ready > 0 && (!found || ready == instances)
}

// healthyClusterPhase is the phase CloudNativePG reports for a cluster with nothing left to do.
const healthyClusterPhase = "Cluster in healthy state"

// statusPhaseField is where a Kubernetes object reports its phase.
const statusPhaseField = "phase"

// replicaRestartGrace is how long a promoted cluster is given to show the restart CloudNativePG makes after the
// switch before it is taken as not making one. Variable so a test need not wait.
var replicaRestartGrace = 2 * time.Minute

const postmasterStartSQL = "SELECT pg_postmaster_start_time()"

// postmasterStart is when the database's server process started: a restart changes it, whoever made it and
// whichever CloudNativePG version is running, which no field of the Cluster says on every version.
func (s *ProvisioningService) postmasterStart(ctx context.Context, replica *domain.DatabaseInstance) (string, error) {
	return s.queryPrimary(ctx, replica, postmasterStartSQL)
}

// awaitSettled waits until the promoted cluster has settled after the switch. Switching replica mode off makes
// CloudNativePG restart the instance, and a database that has just left recovery can still be about to go down:
// the steps after it (new passwords, the first backup) would meet that restart half way, and a backup that fails
// there is never taken again. Settled is healthy, and either the server process has started again since before
// the switch (before), or the cluster was seen leaving the healthy phase and returning, or the grace passed with
// neither, which is a restart that never came. The restart may already be over when this first looks.
func (s *ProvisioningService) awaitSettled(ctx context.Context, replica *domain.DatabaseInstance, before string) error {
	ctx, cancel := context.WithTimeout(ctx, replicaPromoteWait)
	defer cancel()
	graceEnds := time.Now().Add(replicaRestartGrace)
	sawUnsettled := false
	for {
		cluster, err := s.k8sClient.GetCRD(ctx, k8s.CNPGClusterGVR, replica.Namespace, replica.Infra.PostgresCluster())
		healthy := err == nil && clusterHealthy(cluster)
		sawUnsettled = sawUnsettled || !healthy
		if healthy {
			started, startErr := s.postmasterStart(ctx, replica)
			restarted := before != "" && started != before
			if startErr == nil && (restarted || sawUnsettled || time.Now().After(graceEnds)) {
				return nil
			}
			err = startErr
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the promoted cluster did not settle before the wait ended: %w", errors.Join(ctx.Err(), err))
		case <-time.After(replicaPromotePoll):
		}
	}
}
