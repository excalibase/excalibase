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
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// inPlaceTemplateKey is the field of the template Secret holding the
// cluster's definition as JSON.
const inPlaceTemplateKey = "cluster.json"

// ErrInPlaceNothingToRebuild is a replace that finds neither the project's
// cluster nor the definition an interrupted replace saved.
var ErrInPlaceNothingToRebuild = errors.New("the project's database cluster and its saved definition are both missing")

// inPlaceTemplateSecret holds the cluster's definition while it is replaced,
// so a replace interrupted after the delete can rebuild it.
func inPlaceTemplateSecret(names domain.InfraNames) string { return names.RestoreTemplateSecret() }

// keptClusterSecrets are what the replacement adopts from the deleted
// cluster: the CA every platform client certificate is signed by, and the
// owner's credential.
func keptClusterSecrets(cluster string) []string {
	return []string{cluster + "-ca", cluster + "-app"}
}

var _ InPlaceCluster = (*K8sBackupAdapter)(nil)

// InPlaceRecoveryTarget resolves req against the project's own backups and
// proves a point-in-time target archived. See InPlaceCluster.
func (a *K8sBackupAdapter) InPlaceRecoveryTarget(ctx context.Context, inst *domain.DatabaseInstance, req domain.RestoreRequest) (map[string]interface{}, error) {
	target, err := a.recoveryTarget(ctx, inst, req)
	if err != nil {
		return nil, err
	}
	if err := a.ensureTargetRecoverable(ctx, inst, req); err != nil {
		return nil, err
	}
	archive, _, err := a.sourceArchive(ctx, inst)
	if err != nil {
		return nil, err
	}
	return a.onLiveHistory(ctx, inst, archive, req, target)
}

// TakeSafetyBackup takes a backup of the running database and waits for it
// to complete. See InPlaceCluster.
func (a *K8sBackupAdapter) TakeSafetyBackup(ctx context.Context, inst *domain.DatabaseInstance) (string, error) {
	a.commitNow(ctx, inst)
	ref, err := a.TriggerManual(ctx, inst)
	if err != nil {
		return "", err
	}
	err = a.poller.WaitUntilReady(ctx, "safety backup "+ref.ID, func(ctx context.Context) (bool, error) {
		refs, err := a.List(ctx, inst)
		if err != nil {
			log.Printf("in-place restore %s: list backups: %v", inst.ProjectID, err)
			return false, nil
		}
		for _, r := range refs {
			if r.ID != ref.ID {
				continue
			}
			if r.Status == backupStatusFailed {
				return false, fmt.Errorf("backup %s failed: %s", ref.ID, r.Error)
			}
			return r.Status == backupStatusCompleted, nil
		}
		return false, nil
	})
	if err != nil {
		return "", err
	}
	return ref.ID, nil
}

// commitNowLimit bounds that commit: the database is closed while it runs.
const commitNowLimit = 30 * time.Second

// commitNowCommand commits without waiting for standbys, which may be down.
var commitNowCommand = []string{"psql", "-X", "-tAq", "-U", defaultPostgresSuperuser, "-d", superuserConnection, "-v", psqlStopOnError,
	"-c", "SET synchronous_commit = local", "-c", "SELECT txid_current()"}

// commitNow commits a transaction on the database about to be copied: Postgres reaches a time only by
// replaying a later commit (EXC-1268). The copy does not depend on it, so a failure is only logged.
func (a *K8sBackupAdapter) commitNow(ctx context.Context, inst *domain.DatabaseInstance) {
	ctx, cancel := context.WithTimeout(ctx, commitNowLimit)
	defer cancel()
	live, err := readCluster(ctx, a.k8sClient, k8s.CNPGClusterGVR, inst.Namespace, inst.Infra.PostgresCluster())
	if err == nil && live != nil {
		_, err = a.k8sClient.ExecInPod(ctx, inst.Namespace, primaryOf(inst, live), postgresContainer, commitNowCommand)
	}
	if err != nil {
		log.Printf("in-place restore %s: commit before the copy: %v", inst.ProjectID, err)
	}
}

// ReplaceDatabase recreates the project's cluster under its own name,
// recovered from its own archive to target. See InPlaceCluster.
func (a *K8sBackupAdapter) ReplaceDatabase(ctx context.Context, inst *domain.DatabaseInstance, target map[string]interface{}) error {
	name := inst.Infra.PostgresCluster()
	template, err := a.clusterTemplate(ctx, inst, name)
	if err != nil {
		return notReplaced(err)
	}
	replacement, err := k8s.BuildInPlaceRecovery(template, target)
	if err != nil {
		return notReplaced(err)
	}
	if err := a.k8sClient.KeepSecretsPastOwner(ctx, inst.Namespace, keptClusterSecrets(name)); err != nil {
		return notReplaced(fmt.Errorf("keep the cluster's certificates: %w", err))
	}
	if err := a.removeCluster(ctx, inst.Namespace, name); err != nil {
		return err
	}
	if err := mayGoOnRemoved(ctx); err != nil {
		return err
	}
	if err := a.k8sClient.ApplyCRD(ctx, k8s.CNPGClusterGVR, inst.Namespace, replacement); err != nil {
		return fmt.Errorf("create the recovered cluster: %w", err)
	}
	if err := a.waitForRecoveredCluster(ctx, inst.Namespace, inst.ProjectID); err != nil {
		return fmt.Errorf(wrappedPair, ErrNeverReady, err)
	}
	if err := provisioner.EnsureDocumentDBService(ctx, a.k8sClient, inst.Namespace, inst.ProjectID, inst.DocumentDB); err != nil {
		return err
	}
	if err := a.k8sClient.DeleteSecret(ctx, inst.Namespace, inPlaceTemplateSecret(inst.Infra)); err != nil {
		log.Printf("in-place restore %s: remove the saved cluster definition: %v", inst.ProjectID, err)
	}
	return nil
}

// clusterTemplate is the definition the replacement is built from. See
// replacementTemplate.
func (a *K8sBackupAdapter) clusterTemplate(ctx context.Context, inst *domain.DatabaseInstance, name string) (*unstructured.Unstructured, error) {
	return replacementTemplate(ctx, a.k8sClient, k8s.CNPGClusterGVR, inst, name)
}

// DatabaseIdentity names the project's cluster. See DatabaseIdentifier.
func (a *K8sBackupAdapter) DatabaseIdentity(ctx context.Context, inst *domain.DatabaseInstance) (string, bool, error) {
	return clusterIdentityOf(ctx, a.k8sClient, k8s.CNPGClusterGVR, inst.Namespace, inst.Infra.PostgresCluster())
}

// removeCluster deletes the cluster and waits until it, its pods and its
// volumes are gone: the replacement takes the same names.
func (a *K8sBackupAdapter) removeCluster(ctx context.Context, namespace, name string) error {
	exists, err := a.k8sClient.CRDExists(ctx, k8s.CNPGClusterGVR, namespace, name)
	if err != nil {
		return notReplaced(fmt.Errorf("read the project's cluster: %w", err))
	}
	if exists {
		remove := func(ctx context.Context) error { return deleteShut(ctx, a.k8sClient, shutCNPG, namespace, name) }
		if err := deleteClusterBy(ctx, a.k8sClient, a.poller, k8s.CNPGClusterGVR, namespace, name, remove); err != nil {
			return err
		}
	}
	return a.poller.WaitUntilClear(ctx, "cluster "+name+" removed", func(ctx context.Context) ([]string, error) {
		return a.clusterLeftovers(ctx, namespace, name)
	})
}

// clusterLeftovers names what is left of a deleted cluster.
func (a *K8sBackupAdapter) clusterLeftovers(ctx context.Context, namespace, name string) ([]string, error) {
	left := []string{}
	exists, err := a.k8sClient.CRDExists(ctx, k8s.CNPGClusterGVR, namespace, name)
	if err != nil {
		return nil, err
	}
	if exists {
		left = append(left, "cluster "+name)
	}
	pods, err := a.k8sClient.GetPods(ctx, namespace, "cnpg.io/cluster="+name)
	if err != nil {
		return nil, err
	}
	for _, pod := range pods {
		left = append(left, "pod "+pod.Name)
	}
	claims, err := a.k8sClient.ListPVCs(ctx, namespace)
	if err != nil {
		return nil, err
	}
	for _, claim := range claims {
		if isClusterVolume(claim, name) {
			left = append(left, "volume "+claim)
		}
	}
	return left, nil
}

// isClusterVolume reports whether claim is one of cluster's instance volumes:
// <cluster>-<serial>, or <cluster>-<serial>-wal.
func isClusterVolume(claim, cluster string) bool {
	rest, ok := strings.CutPrefix(claim, cluster+"-")
	if !ok || rest == "" {
		return false
	}
	rest = strings.TrimSuffix(rest, "-wal")
	for _, r := range rest {
		if r < '0' || r > '9' {
			return false
		}
	}
	return rest != ""
}
