package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Bug 58: a copy that was not ready when a password changed has its old sessions ended
// here, once it is ready. The work is the project's pending_session_ends rows, so it survives
// a restart and is the same for every provisioning pod; the copies reconciler's leader runs it
// under the project's lease, so it never overlaps a reset.

// requirePositionSQL fails unless this instance, now a primary, has written past position: a copy that
// was promoted must hold the password change before its old sessions are judged.
func requirePositionSQL(position string) string {
	return fmt.Sprintf(`DO $excalibase_require_position$
BEGIN
  IF pg_catalog.pg_is_in_recovery() OR NOT (pg_catalog.pg_current_wal_lsn() >= '%[1]s'::pg_lsn) THEN
    RAISE EXCEPTION 'the instance does not hold the password change';
  END IF;
END
$excalibase_require_position$;
`, position)
}

// ProjectsWithLateSessions lists the projects that have a copy waiting for its old sessions to end.
func (s *ProvisioningService) ProjectsWithLateSessions(ctx context.Context) ([]string, error) {
	queue, ok := s.store.(storage.PendingSessionEndStore)
	if !ok {
		return nil, nil
	}
	return queue.ProjectsWithPendingSessionEnds(ctx)
}

// EndLateSessions ends, on each copy that is now ready, the old sessions of a reset it was not ready for.
// A copy that is still not ready stays queued; one that was removed is forgotten. The caller holds the project's lease.
func (s *ProvisioningService) EndLateSessions(ctx context.Context, inst *domain.DatabaseInstance) error {
	queue, ok := s.store.(storage.PendingSessionEndStore)
	if !ok || s.k8sClient == nil {
		return nil
	}
	rows, err := queue.PendingSessionEnds(ctx, inst.ProjectID)
	if err != nil || len(rows) == 0 {
		return err
	}
	cluster, err := s.k8sClient.GetCRD(ctx, k8s.CNPGClusterGVR, inst.Namespace, inst.Infra.PostgresCluster())
	if err != nil {
		return fmt.Errorf(errReadClusterFmt, inst.ProjectID, err)
	}
	primary, _, _ := unstructured.NestedString(cluster.Object, cnpgStatusField, currentPrimaryField)
	healthy, _, _ := unstructured.NestedStringSlice(cluster.Object, cnpgStatusField, "instancesStatus", "healthy")
	instances, _, _ := unstructured.NestedStringSlice(cluster.Object, cnpgStatusField, "instanceNames")
	var errs []error
	for _, row := range rows {
		if err := s.endLateCopy(ctx, queue, inst, row, primary, healthy, instances); err != nil {
			errs = append(errs, fmt.Errorf("end the old sessions of copy %s: %w", row.Pod, err))
		}
	}
	return errors.Join(errs...)
}

func (s *ProvisioningService) endLateCopy(ctx context.Context, queue storage.PendingSessionEndStore, inst *domain.DatabaseInstance,
	row storage.PendingSessionEnd, primary string, healthy, instances []string) error {

	if !slices.Contains(instances, row.Pod) {
		return queue.ClearPendingSessionEnd(ctx, row.ProjectID, row.Pod, row.ResetAt)
	}
	if !slices.Contains(healthy, row.Pod) || primary == "" || !walPosition.MatchString(row.Position) {
		return nil
	}
	// Every session, not only those opened before the reset: until it replayed the change the copy still took the old
	// password. An app already on the new one reconnects once, as it does on a ready copy.
	end := terminateRoleSessionsSQL(row.Roles...)
	script := awaitReplaySQL(row.Position) + end
	if row.Pod == primary {
		script = requirePositionSQL(row.Position) + end
	}
	if _, err := s.k8sClient.ExecInPodStdin(ctx, inst.Namespace, row.Pod, postgresContainer, sessionPsql, script); err != nil {
		return fmt.Errorf("end sessions left by the reset of %s: %w", row.ResetAt.UTC().Format(time.RFC3339), err)
	}
	return queue.ClearPendingSessionEnd(ctx, row.ProjectID, row.Pod, row.ResetAt)
}
