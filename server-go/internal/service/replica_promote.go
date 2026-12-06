package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/pgroles"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

var (
	// ErrReplicaNotReady is a promotion of a replica whose pod is not ready: it is still starting or catching up.
	ErrReplicaNotReady = errors.New("this read replica is not ready yet: wait until it is running, then promote it")
	// ErrReplicaPromoteUnavailable is a promotion on a platform that cannot do it: it needs the cluster, the
	// vault and the credential check of a Kubernetes install, and a store that can promote a row.
	ErrReplicaPromoteUnavailable = errors.New("read replicas cannot be promoted on this platform")
	// ErrPromotionUnfinished is a promotion that began and did not finish. The database may already accept
	// writes; promoting it again finishes the rest, and changes nothing that is done.
	ErrPromotionUnfinished = errors.New("the replica's promotion did not finish: promote it again to complete it")
)

// replicaPromotePoll and replicaPromoteWait are how often, and for how long, a promotion waits for the database to
// leave recovery. Variables so a test need not wait.
var (
	replicaPromotePoll = 2 * time.Second
	replicaPromoteWait = 10 * time.Minute
)

const inRecoverySQL = "SELECT pg_is_in_recovery()"

// PromoteReadReplica turns a ready read replica of sourceID into a standalone primary, once, by hand (EXC-956).
// It takes the replica's lease, switches the CloudNativePG replica cluster off and waits until the database
// accepts writes, then detaches it from its source (the streaming login, its pg_hba line and its ingress
// policy), gives it logins and passwords of its own in the vault, and only then flips its row to a primary.
// Every step after the switch can be repeated, so a promotion that stopped half way is finished by asking again;
// until the row flips, the replica is still listed as one. It never runs by itself, and nothing here can be undone.
func (s *ProvisioningService) PromoteReadReplica(ctx context.Context, sourceID, replicaID string) (*domain.DatabaseInstance, error) {
	promoter, ok := s.store.(storage.ReplicaPromoter)
	if !ok || s.k8sClient == nil || s.vault == nil || s.credVerifier == nil || !s.ReplicaBuilderWired() {
		return nil, ErrReplicaPromoteUnavailable
	}
	source, err := s.promotionSource(ctx, sourceID)
	if err != nil {
		return nil, err
	}
	replica, err := s.promotionReplica(source, replicaID)
	if err != nil {
		return nil, err
	}
	held, release, err := s.holdProject(ctx, replicaID, OperationPromote, requireActive)
	if err != nil {
		return nil, err
	}
	defer release()
	// The row as it is under the lease, not as it was read before it.
	if replica, err = s.promotionReplica(source, held.ProjectID); err != nil {
		return nil, err
	}
	if err := s.checkPromotable(ctx, replica, source); err != nil {
		return nil, err
	}
	ctx = context.WithoutCancel(ctx)
	if err := s.promoteInCluster(ctx, replica, source); err != nil {
		return nil, fmt.Errorf(wrappedPair, ErrPromotionUnfinished, err)
	}
	limit, err := s.promotionLimit(ctx, source)
	if err != nil {
		return nil, fmt.Errorf(wrappedPair, ErrPromotionUnfinished, err)
	}
	if err := promoter.PromoteReplica(replica.ProjectID, source.Username, limit); err != nil {
		return nil, fmt.Errorf(wrappedPair, ErrPromotionUnfinished, s.promotionRefusal(err, limit, source))
	}
	return s.store.FindByProjectID(replica.ProjectID)
}

func (s *ProvisioningService) promotionSource(ctx context.Context, sourceID string) (*domain.DatabaseInstance, error) {
	source, err := s.store.FindByProjectID(sourceID)
	if err != nil || source == nil {
		return nil, fmt.Errorf(namedFormat, ErrProjectNotFound, sourceID)
	}
	if err := s.orgGuard.CheckOrg(ctx, source.OrgID); err != nil {
		return nil, err
	}
	return source, nil
}

// promotionReplica reads the replica and checks it is one of this source's org. A project of another org, or a
// replica of another source, is not found: the answer tells a caller nothing about databases that are not theirs.
// A database of the org that is no replica any more says so, so a second promotion is told it already happened.
func (s *ProvisioningService) promotionReplica(source *domain.DatabaseInstance, replicaID string) (*domain.DatabaseInstance, error) {
	replica, err := s.store.FindByProjectID(replicaID)
	if err != nil || replica == nil || replica.OrgID != source.OrgID || replicaID == source.ProjectID {
		return nil, fmt.Errorf(namedFormat, ErrProjectNotFound, replicaID)
	}
	if !replica.IsReadReplica() {
		return nil, fmt.Errorf(banBusyFormat, storage.ErrNotAReplica, replicaID)
	}
	if replica.SourceProjectID != source.ProjectID {
		return nil, fmt.Errorf(namedFormat, ErrProjectNotFound, replicaID)
	}
	return replica, nil
}

// checkPromotable refuses a replica whose pod is not ready, and an organisation with no project slot left,
// before anything is changed: a promotion refused at the end would leave a writable database behind a refusal.
func (s *ProvisioningService) checkPromotable(ctx context.Context, replica, source *domain.DatabaseInstance) error {
	ready, err := s.k8sClient.IsPodReady(ctx, replica.Namespace, replica.Infra.PostgresPrimaryPod())
	if err != nil || !ready {
		return fmt.Errorf(banBusyFormat, ErrReplicaNotReady, replica.ProjectID)
	}
	limit, err := s.promotionLimit(ctx, source)
	if err != nil {
		return err
	}
	held, err := s.store.CountOrgProjects(source.OrgID)
	if err != nil {
		return fmt.Errorf("%w: count org projects: %v", ErrProjectStoreUnavailable, err)
	}
	if storage.CheckOrgProjectSlot(held, limit) != nil {
		return &OrgProjectLimitError{Limit: limit, Tier: source.Tier}
	}
	return nil
}

// promotionLimit is how many projects the source's organisation may hold: the promoted replica becomes one.
func (s *ProvisioningService) promotionLimit(ctx context.Context, source *domain.DatabaseInstance) (int, error) {
	tier, err := s.orgTier(ctx, source.OrgID)
	if err != nil {
		return 0, err
	}
	return s.orgProjectLimit(ctx, tier)
}

func (s *ProvisioningService) promotionRefusal(err error, limit int, source *domain.DatabaseInstance) error {
	if errors.Is(err, storage.ErrOrgProjectLimitReached) {
		return &OrgProjectLimitError{Limit: limit, Tier: source.Tier}
	}
	return err
}

// promoteInCluster is every step that touches the cluster, the source and the vault. Each can run again.
func (s *ProvisioningService) promoteInCluster(ctx context.Context, replica, source *domain.DatabaseInstance) error {
	access, err := replicaStreaming(replica, source)
	if err != nil {
		return err
	}
	builder := &kubeReplicaBuilder{s: s}
	tier, err := builder.replicaTier(ctx, replica, source)
	if err != nil {
		return err
	}
	if err := builder.applyReplicaCluster(ctx, replica, source, tier, access, replicaSecretsOf(replica), true); err != nil {
		return fmt.Errorf("switch the replica cluster off: %w", err)
	}
	if err := s.awaitWritable(ctx, replica); err != nil {
		return err
	}
	// Only now: a source that lost the login before the promotion would have starved a replica that was still
	// meant to stream. The promoted database no longer asks for it.
	if err := s.removeReplicaAccess(ctx, replica); err != nil {
		return fmt.Errorf("take the replica off its source: %w", err)
	}
	promoted := promotedView(replica)
	if err := s.closeStreamingLogins(ctx, promoted); err != nil {
		return err
	}
	return s.issuePromotedCredentials(ctx, promoted, source)
}

// promotedView is the replica as the project it becomes: a primary that names no source.
func promotedView(replica *domain.DatabaseInstance) *domain.DatabaseInstance {
	promoted := replica.Clone()
	promoted.Kind, promoted.SourceProjectID = domain.KindPrimary, ""
	return promoted
}

// awaitWritable waits until the replica's database has left recovery, so it takes writes.
func (s *ProvisioningService) awaitWritable(ctx context.Context, replica *domain.DatabaseInstance) error {
	ctx, cancel := context.WithTimeout(ctx, replicaPromoteWait)
	defer cancel()
	for {
		out, err := s.queryPrimary(ctx, replica, inRecoverySQL)
		if err == nil && out == "f" {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the database did not leave recovery before the wait ended: %w", errors.Join(ctx.Err(), err))
		case <-time.After(replicaPromotePoll):
		}
	}
}

// queryPrimary runs one statement as the superuser on the project's primary pod and returns its trimmed output.
func (s *ProvisioningService) queryPrimary(ctx context.Context, inst *domain.DatabaseInstance, statement string) (string, error) {
	primary, err := clusterPrimary(ctx, s.k8sClient, inst)
	if err != nil {
		return "", err
	}
	out, err := s.k8sClient.ExecInPod(ctx, inst.Namespace, primary, postgresContainer,
		[]string{"psql", "-U", defaultPostgresSuperuser, "-X", "-t", "-A", "-c", statement})
	return strings.TrimSpace(out), err
}

// closeStreamingLogins ends every replication login the source's replicas used. The promoted database carries
// them from the base backup, with passwords the source and its other replicas still hold; none may log in here.
func (s *ProvisioningService) closeStreamingLogins(ctx context.Context, promoted *domain.DatabaseInstance) error {
	primary, err := clusterPrimary(ctx, s.k8sClient, promoted)
	if err != nil {
		return err
	}
	statement := fmt.Sprintf(`DO $close$ DECLARE login name; BEGIN
  FOR login IN SELECT rolname FROM pg_roles WHERE rolname LIKE '%s%%' LOOP
    EXECUTE format('ALTER ROLE %%I NOLOGIN NOREPLICATION PASSWORD NULL', login);
  END LOOP;
END $close$;`, k8s.StreamingRolePrefix)
	input := pgroles.PinnedSearchPath + pgroles.QuietSessionSQL() + statement + "\n"
	psql := []string{"psql", "-U", defaultPostgresSuperuser, "-q", "-v", psqlStopOnError, "-f", "-"}
	if _, err := s.k8sClient.ExecInPodStdin(ctx, promoted.Namespace, primary, postgresContainer, psql, input); err != nil {
		return fmt.Errorf("close the replication logins the replica carried: %w", withoutVerifiers(err))
	}
	return nil
}

// issuePromotedCredentials gives the promoted database a password of its own for every login its source files, and
// files each in the vault under its own project. The roles came with the base backup and still hold the source's
// passwords; after this none does. A login that signs in by certificate has no password to change.
func (s *ProvisioningService) issuePromotedCredentials(ctx context.Context, promoted, source *domain.DatabaseInstance) error {
	sourceFiled, err := s.filedCredentialPaths(source.ProjectID)
	if err != nil {
		return err
	}
	filed, err := s.filedCredentialPaths(promoted.ProjectID)
	if err != nil {
		return err
	}
	var changed []string
	for _, target := range s.promotedTargets(source, sourceFiled) {
		viaCertificate, err := s.authenticatesByCertificate(source.ProjectID, target.role)
		if err != nil {
			return err
		}
		if viaCertificate {
			continue
		}
		if err := s.rotateRoleCredential(ctx, promoted, target, filed); err != nil {
			return fmt.Errorf("give the promoted database its own %s login: %w", target.role, err)
		}
		changed = append(changed, target.username)
	}
	if err := s.endRotatedSessions(ctx, promoted, changed); err != nil {
		log.Printf("replica %s: promoted, but old sessions remain: %v", promoted.ProjectID, err)
	}
	return nil
}

// promotedTargets are the logins to give new passwords: the platform's own that the source files, then the owner.
func (s *ProvisioningService) promotedTargets(source *domain.DatabaseInstance, sourceFiled map[string]bool) []credentialRotationTarget {
	var targets []credentialRotationTarget
	for _, target := range rotationTargets(source, sourceFiled) {
		target.noClusterSecret = true
		targets = append(targets, target)
	}
	return targets
}
