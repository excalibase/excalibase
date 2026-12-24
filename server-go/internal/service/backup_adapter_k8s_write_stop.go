package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// clusterWriteAttempts outlasts the operator writing the cluster's status at the same time.
const clusterWriteAttempts = 5

const (
	readClusterFailed  = "read the project's cluster: %w"
	writeClusterFailed = "write the cluster: %w"
)

var errNoRunningCluster = errors.New("the project's database cluster is not there")

// StopWrites closes the cluster to the network and ends the sessions that
// were open. See DatabaseWriteStopper.
func (a *K8sBackupAdapter) StopWrites(ctx context.Context, inst *domain.DatabaseInstance) error {
	run, err := a.primarySQL(ctx, inst)
	if err == nil {
		_, err = run(ctx, answersSQL)
	}
	if err != nil {
		return errors.Join(ErrNothingClosed, err)
	}
	if err := a.rewriteCluster(ctx, inst, func(c *unstructured.Unstructured) (*unstructured.Unstructured, bool) {
		return k8s.WithRestoreClosed(c), true
	}); err != nil {
		return err
	}
	if err := waitForHBA(ctx, run, "closed pg_hba written", hbaClosedSQL); err != nil {
		return err
	}
	return endNetworkSessions(ctx, run)
}

// ResumeWrites opens the cluster and reads that back from the instance. A
// cluster that is gone holds nothing. See DatabaseWriteStopper.
func (a *K8sBackupAdapter) ResumeWrites(ctx context.Context, inst *domain.DatabaseInstance) error {
	err := a.rewriteCluster(ctx, inst, k8s.WithoutRestoreClosed)
	if errors.Is(err, errNoRunningCluster) {
		return nil
	}
	if err != nil {
		return err
	}
	run, err := a.primarySQL(ctx, inst)
	if err == nil {
		err = waitForHBA(ctx, run, "open pg_hba written", hbaOpenSQL)
	}
	if err == nil {
		_, err = run(ctx, reloadSQL)
	}
	if err != nil {
		return fmt.Errorf("see the database open again: %w", err)
	}
	return nil
}

// rewriteCluster writes what rewrite makes of the project's cluster.
func (a *K8sBackupAdapter) rewriteCluster(ctx context.Context, inst *domain.DatabaseInstance,
	rewrite func(*unstructured.Unstructured) (*unstructured.Unstructured, bool)) error {
	return rewriteCluster(ctx, a.k8sClient, k8s.CNPGClusterGVR, inst.Namespace, inst.Infra.PostgresCluster(), rewrite)
}

// rewriteCluster writes what rewrite makes of a database's cluster, read
// again when the write meets another writer.
func rewriteCluster(ctx context.Context, kube k8s.KubeClient, gvr schema.GroupVersionResource, namespace, name string,
	rewrite func(*unstructured.Unstructured) (*unstructured.Unstructured, bool)) error {
	var err error
	for range clusterWriteAttempts {
		var live *unstructured.Unstructured
		live, err = readCluster(ctx, kube, gvr, namespace, name)
		if err != nil {
			return fmt.Errorf(readClusterFailed, err)
		}
		if live == nil {
			return errNoRunningCluster
		}
		changed, differs := rewrite(live)
		if !differs {
			return nil
		}
		if err = kube.UpdateCRD(ctx, gvr, namespace, changed); err == nil || !apierrors.IsConflict(err) {
			break
		}
	}
	if err != nil {
		return fmt.Errorf(writeClusterFailed, err)
	}
	return nil
}

// primarySQL runs scripts on the cluster's primary.
func (a *K8sBackupAdapter) primarySQL(ctx context.Context, inst *domain.DatabaseInstance) (superuserSQL, error) {
	live, err := readCluster(ctx, a.k8sClient, k8s.CNPGClusterGVR, inst.Namespace, inst.Infra.PostgresCluster())
	if err != nil {
		return nil, fmt.Errorf(readClusterFailed, err)
	}
	if live == nil {
		return nil, errNoRunningCluster
	}
	pod := primaryOf(inst, live)
	return func(ctx context.Context, script string) (string, error) {
		return a.k8sClient.ExecInPodStdin(ctx, inst.Namespace, pod, postgresContainer, superuserScriptCommand, script)
	}, nil
}

// DatabaseAnswers asks the primary. See DatabaseWriteStopper.
func (a *K8sBackupAdapter) DatabaseAnswers(ctx context.Context, inst *domain.DatabaseInstance) bool {
	run, err := a.primarySQL(ctx, inst)
	if err != nil {
		return !errors.Is(err, errNoRunningCluster)
	}
	_, err = run(ctx, answersSQL)
	return err == nil
}
