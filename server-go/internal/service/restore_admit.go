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
	if err := a.rewriteCluster(ctx, inst, k8s.WithoutUnmatchedHold); err != nil {
		return err
	}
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
