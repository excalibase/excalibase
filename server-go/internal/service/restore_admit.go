package service

import (
	"context"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// EXC-1293: a database restored in place opens to the network once its access is reconciled with the records.

// hbaAdmittedSQL answers t once the lines that keep a rebuilt database shut are gone (k8s.UnmatchedHoldLines).
const hbaAdmittedSQL = "SELECT count(*) = 0 FROM pg_hba_file_rules WHERE type = 'host' AND database = '{all}' " +
	"AND user_name = '{all}' AND address IN ('0.0.0.0', '::') AND netmask IN ('0.0.0.0', '::') AND auth_method = 'reject';\n"

// AdmitCustomers takes the shut lines out of the rebuilt cluster and reads that back from the instance. See
// InPlaceCluster.
func (a *K8sBackupAdapter) AdmitCustomers(ctx context.Context, inst *domain.DatabaseInstance) error {
	// The rebuild took a while: a run that lost its project meanwhile opens nothing (EXC-1395).
	if err := mayGoOnRemoved(ctx); err != nil {
		return err
	}
	write := func(open clusterRewrite) error { return a.rewriteCluster(ctx, inst, open) }
	if err := sendOpening(write, k8s.WithoutUnmatchedHold); err != nil {
		return err
	}
	// From here customers may write to it, so a failure is finished later and never undone (EXC-1388).
	if err := a.seeOpen(ctx, inst); err != nil {
		return fmt.Errorf(wrappedPair, errOpenedUnfinished, err)
	}
	return nil
}

// seeOpen waits for the primary to have the file without the shut lines, and loads it.
func (a *K8sBackupAdapter) seeOpen(ctx context.Context, inst *domain.DatabaseInstance) error {
	run, err := a.primarySQL(ctx, inst)
	if err == nil {
		err = waitForHBA(ctx, run, "rebuilt database opened", hbaAdmittedSQL)
	}
	if err == nil {
		_, err = run(ctx, reloadSQL)
	}
	if err != nil {
		return fmt.Errorf("see the rebuilt database open: %w", err)
	}
	return nil
}

// FinishOpening says whether a database a restore opened serves. See openingFinisher. It asks the primary
// only, as the run does: the other copies take their file from the cluster.
func (a *K8sBackupAdapter) FinishOpening(ctx context.Context, inst *domain.DatabaseInstance) error {
	cluster, err := readCluster(ctx, a.k8sClient, k8s.CNPGClusterGVR, inst.Namespace, inst.Infra.PostgresCluster())
	if err != nil {
		return fmt.Errorf(readClusterFailed, err)
	}
	// No cluster serves nobody.
	if cluster == nil {
		return errNotOpened
	}
	// One being removed serves only until it is gone.
	if _, shut := k8s.WithoutUnmatchedHold(cluster); shut || cluster.GetDeletionTimestamp() != nil {
		return errNotOpened
	}
	ctx, cancel := context.WithTimeout(ctx, finishOpeningLimit)
	defer cancel()
	return a.seeOpen(ctx, inst)
}

// NeverOpened says the cluster there is one a restore rebuilt and admitted nobody to. See ShutDatabase. The project's row
// has to agree: an opening is on record there before it is sent, so a database that was open for a moment is copied.
func (a *K8sBackupAdapter) NeverOpened(ctx context.Context, inst *domain.DatabaseInstance) (bool, error) {
	if openingMayHaveHappened(inst) {
		return false, nil
	}
	cluster, err := readCluster(ctx, a.k8sClient, k8s.CNPGClusterGVR, inst.Namespace, inst.Infra.PostgresCluster())
	if err != nil {
		return false, fmt.Errorf(readClusterFailed, err)
	}
	return cluster != nil && k8s.ShutSinceRebuilt(cluster), nil
}
