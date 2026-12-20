package service

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"k8s.io/client-go/util/retry"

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
	prepared, err := s.preparePromotion(ctx, sourceID, replicaID)
	if err != nil {
		return nil, err
	}
	defer prepared.release()
	return s.completePromotion(context.WithoutCancel(ctx), prepared)
}

// preparedPromotion is a promotion that passed every check and holds the replica's lease: nothing has changed yet.
// Whoever holds it must call release.
type preparedPromotion struct {
	promoter storage.ReplicaPromoter
	source   *domain.DatabaseInstance
	replica  *domain.DatabaseInstance
	backup   *promotionBackup
	release  func()
}

// preparePromotion refuses what cannot be promoted, before anything is changed, and takes the lease.
func (s *ProvisioningService) preparePromotion(ctx context.Context, sourceID, replicaID string) (*preparedPromotion, error) {
	promoter, ok := s.store.(storage.ReplicaPromoter)
	if !ok || s.k8sClient == nil || s.vault == nil || s.credVerifier == nil || !s.ReplicaBuilderWired() {
		return nil, ErrReplicaPromoteUnavailable
	}
	source, err := s.promotionSource(ctx, sourceID)
	if err != nil {
		return nil, err
	}
	if _, err = s.promotionReplica(source, replicaID); err != nil {
		return nil, err
	}
	runners, ok := s.claimer().(promotionRunnerClaimer)
	if !ok {
		return nil, ErrReplicaPromoteUnavailable
	}
	held, releaseLifecycle, err := s.holdProject(ctx, replicaID, OperationPromote, requireActive)
	if err != nil {
		return nil, err
	}
	releaseRunner, claimed, err := runners.ClaimPromotionRunner(ctx, replicaID)
	if err != nil || !claimed {
		releaseLifecycle()
		return nil, errors.Join(ErrProjectOperationRunning, err)
	}
	release := func() { releaseRunner(); releaseLifecycle() }
	prepared := &preparedPromotion{promoter: promoter, source: source, release: release}
	if prepared.replica, prepared.backup, err = s.checkUnderLease(ctx, source, held.ProjectID); err != nil {
		release()
		return nil, err
	}
	return prepared, nil
}

// checkUnderLease reads the replica as it is under the lease, not as it was read before it, and checks it.
func (s *ProvisioningService) checkUnderLease(ctx context.Context, source *domain.DatabaseInstance, replicaID string) (*domain.DatabaseInstance, *promotionBackup, error) {
	replica, err := s.promotionReplica(source, replicaID)
	if err != nil {
		return nil, nil, err
	}
	if err := s.checkPromotable(ctx, replica, source); err != nil {
		return nil, nil, err
	}
	backup, err := s.promotionBackupPlan(ctx, replica)
	return replica, backup, err
}

// completePromotion runs a prepared promotion to its end. It does not release the lease.
func (s *ProvisioningService) completePromotion(ctx context.Context, prepared *preparedPromotion) (*domain.DatabaseInstance, error) {
	replica, source := prepared.replica, prepared.source
	if err := s.promoteInCluster(ctx, replica, source, prepared.backup); err != nil {
		return nil, fmt.Errorf(wrappedPair, ErrPromotionUnfinished, err)
	}
	limit, err := s.promotionLimit(ctx, source)
	if err != nil {
		return nil, fmt.Errorf(wrappedPair, ErrPromotionUnfinished, err)
	}
	promotion := storage.Promotion{OwnerUsername: source.Username, Backup: prepared.backup.rowSettings()}
	if err := prepared.promoter.PromoteReplica(replica.ProjectID, promotion, limit); err != nil {
		return nil, fmt.Errorf(wrappedPair, ErrPromotionUnfinished, s.promotionRefusal(err, limit, source))
	}
	s.dropStreamingSecrets(ctx, replica)
	return s.store.FindByProjectID(replica.ProjectID)
}

// dropStreamingSecrets removes, once the row has flipped, the streaming password and the source's CA a replica
// kept in its namespace: the promoted database streams from nothing. A failure is logged; the Secrets are inert.
func (s *ProvisioningService) dropStreamingSecrets(ctx context.Context, replica *domain.DatabaseInstance) {
	names := replicaSecretsOf(replica)
	for _, name := range []string{names.password, names.ca} {
		if err := s.k8sClient.DeleteSecret(ctx, replica.Namespace, name); err != nil {
			log.Printf("replica %s: promoted, but the Secret %s could not be removed: %v", replica.ProjectID, name, err)
		}
	}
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
	full, err := s.orgSlotsFull(source.OrgID, limit)
	if err != nil {
		return err
	}
	if full {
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
func (s *ProvisioningService) promoteInCluster(ctx context.Context, replica, source *domain.DatabaseInstance, backup *promotionBackup) error {
	access, err := replicaStreaming(replica, source)
	if err != nil {
		return err
	}
	if backup != nil {
		if err := s.setUpBackupStore(ctx, replica, backup); err != nil {
			return err
		}
	}
	// Before the switch, so a restart that is over by the time anything looks is still seen. A replica that cannot
	// say leaves "", and the wait then rests on the cluster's phase and the grace.
	startedBefore, _ := s.postmasterStart(ctx, replica)
	if err := s.switchClusterOff(ctx, replica, source, access, backup); err != nil {
		return fmt.Errorf("switch the replica cluster off: %w", err)
	}
	if err := s.awaitWritable(ctx, replica); err != nil {
		return err
	}
	if err := s.awaitSettled(ctx, replica, startedBefore); err != nil {
		return err
	}
	// Only now: a source that lost the login before the promotion would have starved a replica that was still
	// meant to stream. The promoted database no longer asks for it.
	if err := s.removeReplicaAccess(ctx, replica); err != nil {
		return fmt.Errorf("take the replica off its source: %w", err)
	}
	promoted := promotedView(replica)
	if err := s.afterRestart(ctx, "close the logins the replica carried", func(ctx context.Context) error { return s.closeCarriedLogins(ctx, promoted) }); err != nil {
		return err
	}
	if err := s.ensureOwnerSecret(ctx, promoted, source); err != nil {
		return err
	}
	if err := s.afterRestart(ctx, "give the promoted database its own logins", func(ctx context.Context) error { return s.issuePromotedCredentials(ctx, promoted, source) }); err != nil {
		return err
	}
	if backup != nil {
		return s.scheduleFirstBackup(ctx, promoted, backup)
	}
	return nil
}

// switchClusterOff changes the live cluster in place, under the version it was read at and again if it moved:
// the switch, the logins and the archiver, and nothing of the size it runs at.
func (s *ProvisioningService) switchClusterOff(ctx context.Context, replica, source *domain.DatabaseInstance, access k8s.ReplicaStreamingSpec, backup *promotionBackup) error {
	builder := &kubeReplicaBuilder{s: s}
	tier, err := builder.replicaTier(ctx, replica)
	if err != nil {
		return err
	}
	opts, err := builder.replicaClusterOpts(replica, source, tier, access, replicaSecretsOf(replica))
	if err != nil {
		return err
	}
	var archive *k8s.BackupOpts
	if backup != nil {
		archive = backup.clusterOpts()
	}
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		live, err := s.k8sClient.GetCRD(ctx, k8s.CNPGClusterGVR, replica.Namespace, replica.Infra.PostgresCluster())
		if err != nil {
			return fmt.Errorf("read the replica cluster: %w", err)
		}
		promoted := live.DeepCopy()
		if err := k8s.PromoteReplicaCluster(promoted, opts, archive); err != nil {
			return err
		}
		return s.k8sClient.UpdateCRD(ctx, k8s.CNPGClusterGVR, replica.Namespace, promoted)
	})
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

// closeCarriedRolesSQL ends every replication login the source's replicas used that the base backup carried: a role
// named replica_ that can replicate (the underscore is escaped, so a customer's "replicator" is left alone). Roles
// belong to the cluster, so one statement in any database closes them.
const closeCarriedRolesSQL = `DO $close$ DECLARE login name; BEGIN
  FOR login IN SELECT rolname FROM pg_roles WHERE rolname LIKE 'replica\_%' AND rolreplication LOOP
    EXECUTE format('ALTER ROLE %I NOLOGIN NOREPLICATION PASSWORD NULL', login);
  END LOOP;
END $close$;`

// subscribedDatabasesSQL lists, hex encoded one per line so no name can break a line, the databases that hold a
// subscription. The catalog is shared by the cluster but a subscription can only be altered in its own database.
const subscribedDatabasesSQL = `SELECT DISTINCT encode(convert_to(d.datname, 'UTF8'), 'hex') FROM pg_subscription s JOIN pg_database d ON d.oid = s.subdbid`

// disableSubscriptionsSQL stops every subscription the base backup carried into the database it runs in, which
// would otherwise start applying a publisher's changes under this database's name.
const disableSubscriptionsSQL = `DO $disable$ DECLARE carried name; BEGIN
  FOR carried IN SELECT subname FROM pg_subscription WHERE subdbid = (SELECT oid FROM pg_database WHERE datname = current_database()) LOOP
    EXECUTE format('ALTER SUBSCRIPTION %I DISABLE', carried);
  END LOOP;
END $disable$;`

// closeCarriedLogins closes what the base backup carried over that must not act in a database of its own: the
// replication logins, and the subscriptions of every database, each disabled where it lives. The roles come with
// the base backup and carry passwords the source and its other replicas still hold.
func (s *ProvisioningService) closeCarriedLogins(ctx context.Context, promoted *domain.DatabaseInstance) error {
	if err := s.execAsSuperuser(ctx, promoted, "", closeCarriedRolesSQL); err != nil {
		return fmt.Errorf("close the logins the replica carried: %w", err)
	}
	listed, err := s.queryPrimary(ctx, promoted, subscribedDatabasesSQL)
	if err != nil {
		return fmt.Errorf("list the subscriptions the replica carried: %w", withoutVerifiers(err))
	}
	for _, line := range strings.Fields(listed) {
		name, err := hex.DecodeString(line)
		if err != nil {
			return fmt.Errorf("read a database name the replica carried: %w", err)
		}
		if err := s.execAsSuperuser(ctx, promoted, string(name), disableSubscriptionsSQL); err != nil {
			return fmt.Errorf("disable the subscriptions of a database the replica carried: %w", err)
		}
	}
	return nil
}

// superuserPsql is the command a script runs under. The database is one argument, never part of a statement. psql
// reads a --dbname value that holds "=" or starts with a URI scheme as a connection string, so the name is always
// given as a quoted conninfo entry: it can neither be read as an option nor name another database.
func superuserPsql(database string, variables ...string) []string {
	argv := []string{"psql", "-U", defaultPostgresSuperuser}
	if database != "" {
		argv = append(argv, "--dbname=dbname="+conninfoQuoted(database))
	}
	for _, variable := range variables {
		argv = append(argv, "-v", variable)
	}
	return append(argv, "-q", "-v", psqlStopOnError, "-f", "-")
}

// conninfoQuoted is a value in libpq's connection-string form: single quotes, with \ and ' escaped by a backslash.
func conninfoQuoted(value string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(value) + "'"
}

// execAsSuperuser runs one script as the superuser on the project's primary pod, in a database when one is named
// and in the default otherwise.
func (s *ProvisioningService) execAsSuperuser(ctx context.Context, inst *domain.DatabaseInstance, database, statement string, variables ...string) error {
	primary, err := clusterPrimary(ctx, s.k8sClient, inst)
	if err != nil {
		return err
	}
	input := pgroles.PinnedSearchPath + pgroles.QuietSessionSQL() + statement + "\n"
	if _, err := s.k8sClient.ExecInPodStdin(ctx, inst.Namespace, primary, postgresContainer, superuserPsql(database, variables...), input); err != nil {
		return withoutVerifiers(err)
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
			if err := s.execAsSuperuser(ctx, promoted, "", clearPasswordSQL, "role="+hex.EncodeToString([]byte(target.username))); err != nil {
				return fmt.Errorf("clear the password the %s login carried: %w", target.role, err)
			}
			continue
		}
		if err := s.rotateRoleCredential(ctx, promoted, target, filed); err != nil {
			return fmt.Errorf("give the promoted database its own %s login: %w", target.role, err)
		}
		changed = append(changed, target.username)
	}
	if _, err := s.endRotatedSessions(ctx, promoted, changed); err != nil {
		log.Printf("replica %s: promoted, but old sessions remain: %v", promoted.ProjectID, err)
	}
	return nil
}

// promotedTargets are the logins to give new passwords: the platform's own that the source files, then the owner.
func (s *ProvisioningService) promotedTargets(source *domain.DatabaseInstance, sourceFiled map[string]bool) []credentialRotationTarget {
	return rotationTargets(source, sourceFiled)
}

// clearPasswordSQL removes the password a role came with: a login that signs in by certificate needs none, and the
// one it carries is the source's. The role arrives as the psql variable role, hex encoded, so no name is ever
// written into the statement.
const clearPasswordSQL = `SELECT format('ALTER ROLE %I PASSWORD NULL', convert_from(decode(:'role', 'hex'), 'UTF8')) \gexec`
