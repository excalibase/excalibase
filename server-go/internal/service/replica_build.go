package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/util/retry"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// ErrReplicaNeedsReaderLogin is a source with no read-only login filed: a replica serves reads through that
// login alone, so the source gets one first.
var ErrReplicaNeedsReaderLogin = errors.New("the database needs a read-only login before it can have a read replica: add it under connection details first")

const (
	replicaPollEvery = 2 * time.Second
	// replicaRefreshEvery keeps the row's clock moving while pg_basebackup copies the database, so a sweep that
	// reads a quiet PROVISIONING row as dead leaves a slow copy alone. A delete does not wait for it: a replica
	// can always be deleted, and the wait ends on the next refresh.
	replicaRefreshEvery = time.Minute
	// replicaWaitLimit is how long a copy of a large database may take. The wait is progress-based: it ends
	// early when the row is deleted, and refreshes the row while it waits.
	replicaWaitLimit = 6 * time.Hour

	// replicaUndoLimit bounds the removal of what an interrupted build made.
	replicaUndoLimit = 2 * time.Minute

	replicaSSLMode     = "require"
	replicaStreamingPW = 32
)

// replicaSourceChecker is a builder that can refuse a source before any row is made.
type replicaSourceChecker interface {
	CheckReplicaSource(ctx context.Context, source *domain.DatabaseInstance) error
}

// replicaAccessRemover is a builder that can take a replica's access off its source again.
type replicaAccessRemover interface {
	RemoveReplicaAccess(ctx context.Context, replica *domain.DatabaseInstance) error
}

// UseKubernetesReplicaBuilder wires the builder that makes a replica a CNPG cluster streaming from its source.
func (s *ProvisioningService) UseKubernetesReplicaBuilder() {
	s.replicaBuilder = &kubeReplicaBuilder{s: s}
}

// ReplicaBuilderWired is whether this platform can build a read replica at all.
func (s *ProvisioningService) ReplicaBuilderWired() bool { return s.replicaBuilder != nil }

// kubeReplicaBuilder builds a replica as a CNPG replica cluster in a namespace of its own, fenced like any
// project's, streaming from the source over a login made for it alone.
type kubeReplicaBuilder struct {
	s *ProvisioningService
	// pollEvery and refreshEvery are how often the wait looks at the pod and touches the row; zero is the default.
	pollEvery, refreshEvery time.Duration
}

var (
	_ ReplicaBuilder           = (*kubeReplicaBuilder)(nil)
	_ replicaSourceChecker     = (*kubeReplicaBuilder)(nil)
	_ replicaAccessRemover     = (*kubeReplicaBuilder)(nil)
	_ replicaInterruptedUndoer = (*kubeReplicaBuilder)(nil)
)

// CheckReplicaSource refuses a source that cannot serve a replica's reads.
func (b *kubeReplicaBuilder) CheckReplicaSource(_ context.Context, source *domain.DatabaseInstance) error {
	filed, err := b.s.HasReaderLogin(source.ProjectID)
	if err != nil {
		return err
	}
	if !filed {
		return ErrReplicaNeedsReaderLogin
	}
	return nil
}

// BuildReplica makes the replica's cluster and brings it to ACTIVE; anything it changed on the source or made
// for the replica is undone when a step fails.
func (b *kubeReplicaBuilder) BuildReplica(ctx context.Context, replica, source *domain.DatabaseInstance) error {
	s := b.s
	if s.k8sClient == nil || s.vault == nil {
		return ErrReplicaBuilderUnavailable
	}
	if s.orgGuard != nil {
		if err := s.orgGuard.CheckServingFresh(ctx, source.ProjectID); err != nil {
			return err
		}
	}
	// First, so an id that cannot name a login builds, reserves and undoes nothing.
	access, err := replicaStreaming(replica, source)
	if err != nil {
		return err
	}
	tier, err := b.replicaTier(ctx, replica)
	if err != nil {
		return err
	}
	// The row was admitted against the plan's budget when it was written; this reserves the same size again
	// under the lease so a plan that shrank since, or a budget that was off at admission, still refuses here.
	putBack, err := s.reserveResize(ctx, replica, tier, tier.StorageSize)
	if err != nil {
		return fmt.Errorf("the plan budget does not hold the replica: %w", err)
	}
	err = b.build(ctx, replica, source, tier, access)
	if err != nil {
		b.undo(ctx, replica, access)
		putBack()
	}
	return err
}

// replicaTier is the plan's size for one copy of the tier the replica was created with, with the disk it was
// admitted with. The source's tier may have moved since; the replica keeps the size it was admitted at.
func (b *kubeReplicaBuilder) replicaTier(ctx context.Context, replica *domain.DatabaseInstance) (config.TierConfig, error) {
	tier, err := b.s.tierConfig(ctx, replica.Tier)
	if err != nil {
		return config.TierConfig{}, err
	}
	tier.Instances = 1
	if replica.StorageSize != "" {
		tier.StorageSize = replica.StorageSize
	}
	return tier, nil
}

func replicaStreaming(replica, source *domain.DatabaseInstance) (k8s.ReplicaStreamingSpec, error) {
	role, err := k8s.StreamingRoleName(replica.ProjectID)
	if err != nil {
		return k8s.ReplicaStreamingSpec{}, err
	}
	return k8s.ReplicaStreamingSpec{
		SourceNamespace: source.Namespace, SourceCluster: source.Infra.PostgresCluster(),
		ReplicaNamespace: replica.Namespace, ReplicaCluster: replica.Infra.PostgresCluster(), ReplicaID: replica.ProjectID, Role: role,
	}, nil
}

func (b *kubeReplicaBuilder) build(ctx context.Context, replica, source *domain.DatabaseInstance, tier config.TierConfig, access k8s.ReplicaStreamingSpec) error {
	s := b.s
	if _, err := s.vault.Get(vaultCredentialPath(source.ProjectID, roleReader)); err != nil {
		return fmt.Errorf("read the source's read-only login: %w", err)
	}
	if err := b.ensureNamespace(ctx, replica); err != nil {
		return err
	}
	access.Password = generatePassword(replicaStreamingPW)
	if err := s.k8sClient.EnsureReplicaStreamingAccess(ctx, access); err != nil {
		return fmt.Errorf("let the source stream to the replica: %w", err)
	}
	names, err := b.copySecrets(ctx, replica, source, access)
	if err != nil {
		return err
	}
	if err := b.applyCluster(ctx, replica, source, tier, access, names); err != nil {
		return err
	}
	if err := b.waitReady(ctx, replica); err != nil {
		return err
	}
	return b.activate(ctx, replica, source)
}

func (b *kubeReplicaBuilder) ensureNamespace(ctx context.Context, replica *domain.DatabaseInstance) error {
	exists, err := b.s.k8sClient.NamespaceExists(ctx, replica.Namespace)
	if err != nil {
		return fmt.Errorf("find the replica's namespace: %w", err)
	}
	if exists {
		return nil
	}
	if err := b.s.k8sClient.CreateProjectNamespace(ctx, replica.Namespace, replica.OrgID); err != nil {
		return fmt.Errorf("create the replica's namespace: %w", err)
	}
	return nil
}

type replicaSecretNames struct{ password, ca string }

// replicaSecretsOf names the two Secrets of a replica's namespace its cluster streams with.
func replicaSecretsOf(replica *domain.DatabaseInstance) replicaSecretNames {
	return replicaSecretNames{password: replica.Infra.PostgresCluster() + "-streaming", ca: replica.Infra.PostgresCluster() + "-source-ca"}
}

// copySecrets puts the streaming password and the source's CA certificate into the replica's namespace. The
// source's own CA Secret holds the CA's private key as well; only the certificate is copied.
func (b *kubeReplicaBuilder) copySecrets(ctx context.Context, replica, source *domain.DatabaseInstance, access k8s.ReplicaStreamingSpec) (replicaSecretNames, error) {
	k := b.s.k8sClient
	names := replicaSecretsOf(replica)
	sourceCA, err := k.GetSecret(ctx, source.Namespace, source.Infra.PostgresCASecret())
	if err != nil || len(sourceCA[cnpgCAKey]) == 0 {
		return names, fmt.Errorf("read the source's CA certificate: %w", errors.Join(err, errNoCACertificate))
	}
	for name, data := range map[string]map[string][]byte{
		names.password: {recordUsernameKey: []byte(access.Role), recordPasswordKey: []byte(access.Password)},
		names.ca:       {cnpgCAKey: sourceCA[cnpgCAKey]},
	} {
		if err := k.DeleteSecret(ctx, replica.Namespace, name); err != nil {
			return names, err
		}
		if err := k.CreateSecret(ctx, replica.Namespace, name, data); err != nil {
			return names, fmt.Errorf("write %s: %w", name, err)
		}
	}
	return names, nil
}

var errNoCACertificate = errors.New("the source's CA Secret holds no certificate")

func (b *kubeReplicaBuilder) applyCluster(ctx context.Context, replica, source *domain.DatabaseInstance, tier config.TierConfig, access k8s.ReplicaStreamingSpec, names replicaSecretNames) error {
	opts, err := b.replicaClusterOpts(replica, source, tier, access, names)
	if err != nil {
		return err
	}
	// A replica never runs fewer connections than its primary (Postgres refuses to replicate into fewer).
	opts.Cluster.AtLeastConnections = connectionFloor(ctx, b.s.k8sClient, source.Namespace, source.Infra.PostgresCluster())
	cluster, err := k8s.BuildReadReplicaCluster(opts)
	if err != nil {
		return err
	}
	name := replica.Infra.PostgresCluster()
	if _, err := b.s.k8sClient.GetCRD(ctx, k8s.CNPGClusterGVR, replica.Namespace, name); err == nil {
		return b.replaceCluster(ctx, replica.Namespace, name, cluster)
	}
	if err := b.s.k8sClient.ApplyCRD(ctx, k8s.CNPGClusterGVR, replica.Namespace, cluster); err != nil {
		return fmt.Errorf("deploy the replica cluster: %w", err)
	}
	return nil
}

// replaceCluster puts a repeated build's spec on the cluster that exists, read and replaced under its version, and
// again if another writer got there first. A cluster already switched off replica mode is a promoted database now,
// and a late build leaves it as it is.
func (b *kubeReplicaBuilder) replaceCluster(ctx context.Context, namespace, name string, built *unstructured.Unstructured) error {
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		live, err := b.s.k8sClient.GetCRD(ctx, k8s.CNPGClusterGVR, namespace, name)
		if err != nil {
			return err
		}
		if on, found := replicaSwitch(live); found && !on {
			return nil
		}
		fresh := live.DeepCopy()
		fresh.Object["spec"] = built.DeepCopy().Object["spec"]
		return b.s.k8sClient.UpdateCRD(ctx, k8s.CNPGClusterGVR, namespace, fresh)
	})
	if err != nil {
		return fmt.Errorf("deploy the replica cluster: %w", err)
	}
	return nil
}

// replicaClusterOpts is what the replica's cluster is rendered from, at build and again at promotion.
func (b *kubeReplicaBuilder) replicaClusterOpts(replica, source *domain.DatabaseInstance, tier config.TierConfig, access k8s.ReplicaStreamingSpec, names replicaSecretNames) (k8s.ReadReplicaOpts, error) {
	image, err := config.PostgresImage(replica.PostgresVersion)
	if err != nil {
		return k8s.ReadReplicaOpts{}, fmt.Errorf("resolve the postgres image: %w", err)
	}
	return k8s.ReadReplicaOpts{
		Cluster: k8s.PostgreSQLClusterOpts{
			ProjectID: replica.ProjectID, Infra: replica.Infra, Namespace: replica.Namespace, Tier: tier,
			StorageClass: replica.StorageClass, ImageName: image, DatabaseName: source.DatabaseName,
			MasterUsername: source.Username, Parameters: replica.Parameters,
		},
		SourceProjectID: source.ProjectID, SourceNamespace: source.Namespace, SourceInfra: source.Infra,
		StreamingUser: access.Role, PasswordSecret: names.password, CASecret: names.ca,
	}, nil
}

// errReplicaBuildEnded is a build whose row was deleted, or otherwise left PROVISIONING, while it ran.
var errReplicaBuildEnded = errors.New("the replica's row is no longer being built")

// errReplicaCopyFailed is a copy of the source that CloudNativePG's pg_basebackup job gave up on.
var errReplicaCopyFailed = errors.New("the replica's copy of the source failed repeatedly")

// replicaCopyAttempts is how many failed pg_basebackup pods end the wait (CNPG runs a single-instance replica's
// bootstrap as the pgbasebackup job; the join role is for extra instances): the job retries a few times, and each failed
// pod stays until the job is gone.
const replicaCopyAttempts = 3

func (b *kubeReplicaBuilder) waitLimit() time.Duration {
	if b.s.buildTimeout > 0 {
		return b.s.buildTimeout
	}
	return replicaWaitLimit
}

func (b *kubeReplicaBuilder) every(set, fallback time.Duration) time.Duration {
	if set > 0 {
		return set
	}
	return fallback
}

// waitReady polls the replica's pod until it is ready. While it waits it touches the row, so a delete does not
// take the copy for a stalled build, and it stops as soon as the row is no longer being built.
func (b *kubeReplicaBuilder) waitReady(ctx context.Context, replica *domain.DatabaseInstance) error {
	ctx, cancel := context.WithTimeout(ctx, b.waitLimit())
	defer cancel()
	pod := replica.Infra.PostgresPrimaryPod()
	poll, refresh := b.every(b.pollEvery, replicaPollEvery), b.every(b.refreshEvery, replicaRefreshEvery)
	lastTouch := time.Now()
	for {
		ready, err := b.s.k8sClient.IsPodReady(ctx, replica.Namespace, pod)
		if err == nil && ready {
			return nil
		}
		if time.Since(lastTouch) >= refresh {
			if touchErr := b.touch(replica.ProjectID); touchErr != nil {
				return touchErr
			}
			if copyErr := b.copyFailed(ctx, replica); copyErr != nil {
				return copyErr
			}
			lastTouch = time.Now()
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the replica did not become ready: %w", errors.Join(ctx.Err(), err))
		case <-time.After(poll):
		}
	}
}

// copyFailed says when the pg_basebackup job's pods have failed enough times that waiting longer cannot help. A cluster
// that cannot be listed is not a failure: the pod's own readiness still decides.
func (b *kubeReplicaBuilder) copyFailed(ctx context.Context, replica *domain.DatabaseInstance) error {
	pods, err := b.s.k8sClient.GetPods(ctx, replica.Namespace, "cnpg.io/cluster="+replica.Infra.PostgresCluster()+",cnpg.io/jobRole=pgbasebackup")
	if err != nil {
		return nil
	}
	failed := 0
	for _, pod := range pods {
		if pod.Status.Phase == corev1.PodFailed {
			failed++
		}
	}
	if failed >= replicaCopyAttempts {
		return fmt.Errorf("%w (%d attempts)", errReplicaCopyFailed, failed)
	}
	return nil
}

// touch rewrites the row while it is still PROVISIONING, which moves its updated_at; a row that has left that
// status ends the wait. A store that cannot be reached does not: the next touch tries again.
func (b *kubeReplicaBuilder) touch(projectID string) error {
	stored, err := b.s.store.FindByProjectID(projectID)
	if err != nil {
		log.Printf("read replica %s: read the row while waiting: %v", projectID, err)
		return nil
	}
	if stored == nil || stored.Status != string(domain.StatusProvisioning) {
		return errReplicaBuildEnded
	}
	switch err := b.s.store.UpdateIfStatus(stored, string(domain.StatusProvisioning)); {
	case err == nil:
		return nil
	case errors.Is(err, storage.ErrProjectStatusChanged), errors.Is(err, storage.ErrProjectDeleting):
		return errReplicaBuildEnded
	default:
		log.Printf("read replica %s: refresh the row while waiting: %v", projectID, err)
		return nil
	}
}

// activate files the read-only login for the replica, pointing at the replica, and marks the row running. The
// replica's roles replicate from the source, but the project holds no other credential: nothing here can write.
func (b *kubeReplicaBuilder) activate(ctx context.Context, replica, source *domain.DatabaseInstance) error {
	// Read now, not when the build began: a rotation of the source during a long copy must not be filed stale.
	reader, err := b.s.vault.Get(vaultCredentialPath(source.ProjectID, roleReader))
	if err != nil {
		return fmt.Errorf("read the source's read-only login: %w", err)
	}
	readerPassword := reader[recordPasswordKey]
	host := replica.Infra.PostgresService("rw") + "." + replica.Namespace + ".svc.cluster.local"
	record := map[string]string{"host": host, "port": strconv.Itoa(k8s.PostgresPort), recordDatabaseKey: source.DatabaseName, recordUsernameKey: roleReader, recordPasswordKey: readerPassword}
	if err := b.s.vault.Put(vaultCredentialPath(replica.ProjectID, roleReader), record); err != nil {
		return fmt.Errorf("file the replica's read-only login: %w", err)
	}
	stored, err := b.s.store.FindByProjectID(replica.ProjectID)
	if err != nil {
		return storage.ReadFailed("the replica's row", err)
	}
	if stored == nil {
		return fmt.Errorf("read the replica's row: %w", ErrProjectNotFound)
	}
	if stored.Status != string(domain.StatusProvisioning) && stored.Status != string(domain.StatusActive) {
		return fmt.Errorf("%w: it is %s", errReplicaBuildEnded, stored.Status)
	}
	expected, port := stored.Status, postgresPort
	stored.Host, stored.Port, stored.DatabaseName, stored.Username, stored.SSLMode = host, &port, source.DatabaseName, roleReader, replicaSSLMode
	stored.Status, stored.CurrentStage, stored.FailureReason = string(domain.StatusActive), domain.StageCompleted, ""
	if err := b.s.store.UpdateIfStatus(stored, expected); err != nil {
		return fmt.Errorf("record the running replica: %w", err)
	}
	return nil
}

// undo puts the source back as it was and removes what was made for the replica. A failure here is logged: the
// build's own error is the one the row records, and a retried delete removes the rest.
func (b *kubeReplicaBuilder) undo(ctx context.Context, replica *domain.DatabaseInstance, access k8s.ReplicaStreamingSpec) {
	ctx = context.WithoutCancel(ctx)
	if err := b.s.k8sClient.RemoveReplicaStreamingAccess(ctx, access); err != nil {
		log.Printf("read replica %s: take its access off the source: %v", replica.ProjectID, err)
	}
	if err := b.s.k8sClient.DeleteNamespace(ctx, replica.Namespace); err != nil {
		log.Printf("read replica %s: delete its namespace: %v", replica.ProjectID, err)
	}
	if err := b.s.vault.Delete(vaultCredentialPath(replica.ProjectID, roleReader)); err != nil {
		log.Printf("read replica %s: delete its read-only login: %v", replica.ProjectID, err)
	}
}

// RemoveReplicaAccess takes a deleted replica's login, line and policy off its source.
func (b *kubeReplicaBuilder) RemoveReplicaAccess(ctx context.Context, replica *domain.DatabaseInstance) error {
	source, err := b.s.store.FindByProjectID(replica.SourceProjectID)
	if err != nil {
		return fmt.Errorf("read the replica's source: %w", err)
	}
	if source == nil {
		// A source that is gone took its cluster, and so the access, with it.
		return nil
	}
	if k8s.NamespaceGone(ctx, b.s.k8sClient, source.Namespace) {
		// The namespace took the replica's login, line and policy with it, and calls into it answer Forbidden.
		return nil
	}
	access, err := replicaStreaming(replica, source)
	if err != nil {
		return err
	}
	return b.s.k8sClient.RemoveReplicaStreamingAccess(ctx, access)
}

// UndoInterruptedReplica removes what a build that stopped may have made: the login, line and policy on its
// source, its namespace and its filed login. Each step can run again, and a step that did not finish is an error.
func (b *kubeReplicaBuilder) UndoInterruptedReplica(ctx context.Context, replica *domain.DatabaseInstance) error {
	if b.s.k8sClient == nil || b.s.vault == nil {
		return ErrReplicaBuilderUnavailable
	}
	if !ownsItsNamespace(replica) {
		return fmt.Errorf("the namespace %q is not one a replica made", replica.Namespace)
	}
	if err := b.RemoveReplicaAccess(ctx, replica); err != nil {
		return fmt.Errorf("take its access off the source: %w", err)
	}
	if err := b.s.k8sClient.DeleteNamespace(ctx, replica.Namespace); err != nil {
		return fmt.Errorf("delete its namespace: %w", err)
	}
	if err := b.s.vault.Delete(vaultCredentialPath(replica.ProjectID, roleReader)); err != nil {
		return fmt.Errorf("delete its read-only login: %w", err)
	}
	return nil
}

// removeReplicaAccess is the teardown step: it does nothing for a database that is not a replica.
func (s *ProvisioningService) removeReplicaAccess(ctx context.Context, inst *domain.DatabaseInstance) error {
	if !inst.IsReadReplica() {
		return nil
	}
	remover, ok := s.replicaBuilder.(replicaAccessRemover)
	if !ok {
		return nil
	}
	return remover.RemoveReplicaAccess(ctx, inst)
}

// replicaSwitch is a CloudNativePG cluster's spec.replica.enabled, and whether it names one.
func replicaSwitch(cluster *unstructured.Unstructured) (on, found bool) {
	on, found, _ = unstructured.NestedBool(cluster.Object, "spec", "replica", "enabled")
	return on, found
}
