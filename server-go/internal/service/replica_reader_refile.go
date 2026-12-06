package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/pkg/vault"
)

// refileOutcome is what a rotation tells its caller about the replicas' copy of the read-only login: the
// replicas it could not bring up to date, each with a fixed reason, or that it could not tell which they are.
type refileOutcome struct {
	Stale     []domain.StaleReplica
	Unchecked bool
}

// refileReplicaReaders replaces, after a rotation that changed the source's read-only login, the copy each live
// replica files of it. A replica is a physical standby, so the new password reaches its database through the
// WAL; the filed record in the replica's own project is the only other place that holds it. A re-filed replica
// is announced and its observers told, as the source is, and the reader's sessions on it end once it has
// replayed past the rotation. A replica that cannot be brought up to date is named with a reason: it keeps a
// password that no longer opens the database until a later rotation files it again.
func (s *ProvisioningService) refileReplicaReaders(ctx context.Context, source *domain.DatabaseInstance, rotated []string) refileOutcome {
	if !rotatedReader(rotated) {
		return refileOutcome{}
	}
	replicas, err := s.replicasOf(source.ProjectID)
	if err != nil {
		log.Printf("read replicas of %s: list them to re-file the read-only login: %v", source.ProjectID, err)
		return refileOutcome{Unchecked: true}
	}
	current, err := s.vault.Get(vaultCredentialPath(source.ProjectID, roleReader))
	if err != nil {
		log.Printf("read replicas of %s: read the rotated read-only login: %v", source.ProjectID, err)
	}
	var outcome refileOutcome
	position, positionRead := "", false
	for _, replica := range replicas {
		if !holdsLiveReader(replica) || s.promotionStarted(ctx, replica) {
			continue
		}
		if !positionRead {
			position, positionRead = s.sourceWritePosition(ctx, source), true
		}
		if reason := s.bringReplicaUpToDate(ctx, replica, current[recordPasswordKey], err != nil, position); reason != "" {
			outcome.Stale = append(outcome.Stale, domain.StaleReplica{ReplicaID: replica.ProjectID, Reason: reason})
		}
	}
	return outcome
}

// bringReplicaUpToDate files the new login, tells the platform, and ends the reader's old sessions on the
// replica. It answers the reason it could not, or nothing.
func (s *ProvisioningService) bringReplicaUpToDate(ctx context.Context, replica *domain.DatabaseInstance, password string, unreadable bool, position string) string {
	record, filed, readErr := s.filedReaderRecord(replica)
	if readErr != nil {
		log.Printf("read replica %s: read its filed read-only login: %v", replica.ProjectID, readErr)
		return domain.StaleReasonReadFailed
	}
	if !filed && replica.Status == string(domain.StatusProvisioning) {
		// Still copying: nothing is filed and no session exists. The builder files the password the source
		// holds when the copy ends.
		return ""
	}
	if unreadable {
		return domain.StaleReasonReadFailed
	}
	if err := s.refileReplicaReader(replica, record, filed, password); err != nil {
		log.Printf("read replica %s: re-file the read-only login after a rotation: %v", replica.ProjectID, err)
		return domain.StaleReasonRefileFailed
	}
	s.announceCredentialRotation(ctx, replica.ProjectID, roleReader)
	for _, observer := range s.credentialObservers {
		observer.CredentialsRotated(replica.ProjectID)
	}
	if err := s.endReplicaReaderSessions(ctx, replica, position); err != nil {
		log.Printf("read replica %s: end the read-only login's old sessions: %v", replica.ProjectID, err)
		return domain.StaleReasonReplayLate
	}
	return ""
}

// sourceWritePosition is how far the source's primary has written, which a replica must replay to hold the
// rotation. Empty when sessions are not ended (the feature is off, or this is not a cluster).
func (s *ProvisioningService) sourceWritePosition(ctx context.Context, source *domain.DatabaseInstance) string {
	if !s.endsSessionsOnRotation(ctx) || s.k8sClient == nil || source.DeploymentMode == domain.ModeDocker {
		return ""
	}
	cluster, err := s.k8sClient.GetCRD(ctx, k8s.CNPGClusterGVR, source.Namespace, source.Infra.PostgresCluster())
	if err != nil {
		return unreadWritePosition
	}
	primary, _, _ := unstructured.NestedString(cluster.Object, cnpgStatusField, currentPrimaryField)
	out, err := s.k8sClient.ExecInPodStdin(ctx, source.Namespace, primary, defaultPostgresSuperuser, sessionPsql, "SELECT pg_catalog.pg_current_wal_lsn();\n")
	if err != nil || !walPosition.MatchString(lastOutputLine(out)) {
		return unreadWritePosition
	}
	return lastOutputLine(out)
}

// currentPrimaryField is where a CNPG cluster reports its primary pod.
const currentPrimaryField = "currentPrimary"

// unreadWritePosition says the source's position could not be read, so no replica can be waited for.
const unreadWritePosition = "?"

// endReplicaReaderSessions ends the read-only login's sessions on the replica once it has replayed to position.
// Ending them earlier would only let clients reconnect with the old password.
func (s *ProvisioningService) endReplicaReaderSessions(ctx context.Context, replica *domain.DatabaseInstance, position string) error {
	switch position {
	case "":
		return nil
	case unreadWritePosition:
		return errors.New("the source's write position could not be read")
	}
	cluster, err := s.k8sClient.GetCRD(ctx, k8s.CNPGClusterGVR, replica.Namespace, replica.Infra.PostgresCluster())
	if err != nil {
		return fmt.Errorf("read the replica's cluster: %w", err)
	}
	// Whichever pod the operator names, not the first ordinal: a failover moves it.
	primary, _, _ := unstructured.NestedString(cluster.Object, cnpgStatusField, currentPrimaryField)
	if primary == "" {
		return errors.New("the replica's cluster reports no primary")
	}
	_, err = s.k8sClient.ExecInPodStdin(ctx, replica.Namespace, primary, defaultPostgresSuperuser, sessionPsql,
		awaitReplaySQL(position)+terminateRoleSessionsSQL(roleReader))
	return err
}

func rotatedReader(rotated []string) bool {
	for _, username := range rotated {
		if username == roleReader {
			return true
		}
	}
	return false
}

// holdsLiveReader is a replica that serves reads, or may again: not one being deleted, and not one whose build
// failed, which never filed a login.
func holdsLiveReader(replica *domain.DatabaseInstance) bool {
	return !domain.IsDeletionStatus(replica.Status) && replica.Status != replicaFailed
}

// filedReaderRecord is the read-only login the replica's project has filed, if any. A vault that cannot be
// read is an error, never "nothing filed": that would skip a replica whose record exists.
func (s *ProvisioningService) filedReaderRecord(replica *domain.DatabaseInstance) (map[string]string, bool, error) {
	record, err := s.vault.Get(vaultCredentialPath(replica.ProjectID, roleReader))
	switch {
	case errors.Is(err, vault.ErrNotFound):
		return nil, false, nil
	case err != nil:
		return nil, false, err
	}
	return record, len(record) > 0, nil
}

// refileReplicaReader writes the new password into the replica's filed record. A replica that should have a
// record and has none is an error: it would otherwise stay unreachable with nobody told.
func (s *ProvisioningService) refileReplicaReader(replica *domain.DatabaseInstance, record map[string]string, filed bool, password string) error {
	if !filed {
		return fmt.Errorf("read the replica's filed login: %w", errNoFiledReaderLogin)
	}
	updated := maps.Clone(record)
	updated[recordPasswordKey] = password
	return s.vault.Put(vaultCredentialPath(replica.ProjectID, roleReader), updated)
}

var errNoFiledReaderLogin = errors.New("no read-only login is filed for the replica")

// promotionStarted is a replica whose cluster has been switched off: it is being promoted, holds no reader of the
// source's any more, and must not be filed the source's new password.
func (s *ProvisioningService) promotionStarted(ctx context.Context, replica *domain.DatabaseInstance) bool {
	if s.k8sClient == nil || replica.Namespace == "" {
		return false
	}
	live, err := s.k8sClient.GetCRD(ctx, k8s.CNPGClusterGVR, replica.Namespace, replica.Infra.PostgresCluster())
	if err != nil {
		return false
	}
	enabled, found, _ := unstructured.NestedBool(live.Object, "spec", "replica", "enabled")
	return found && !enabled
}
