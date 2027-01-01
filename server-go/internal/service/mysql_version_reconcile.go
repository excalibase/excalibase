package service

import (
	"context"
	"fmt"
	"log"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// ReconcileMySQLVersions records the version the servers of a running MySQL project are on, where the upgrade's
// own wait never did: this server restarted, the project was paused or the rollout outlasted the wait. A restore
// picks its image from the recorded version. On a single host the upgrade records it itself.
func (s *ProvisioningService) ReconcileMySQLVersions(ctx context.Context) {
	if s.k8sClient == nil {
		return
	}
	instances, err := s.store.FindAll()
	if err != nil {
		log.Printf("ERROR: mysql version reconcile: list projects: %v", err)
		return
	}
	for _, inst := range instances {
		if inst == nil || inst.DBType != domain.MySQL || inst.DeploymentMode == domain.ModeDocker || inst.Status != string(domain.StatusActive) {
			continue
		}
		if err := s.reconcileMySQLVersionOf(ctx, inst); err != nil {
			log.Printf("ERROR: mysql version reconcile: project %s: %v", inst.ProjectID, err)
		}
	}
}

// reconcileMySQLVersionOf looks only upwards in the project's series: a version is never downgraded.
func (s *ProvisioningService) reconcileMySQLVersionOf(ctx context.Context, inst *domain.DatabaseInstance) error {
	mysql, err := s.mysqlProvisioner()
	if err != nil {
		return err
	}
	for _, version := range config.MySQLVersions() {
		if config.MySQLUpgradeAllowed(inst.MySQLVersion, version) != nil {
			continue
		}
		image, err := config.MySQLImage(version)
		if err != nil {
			return err
		}
		runs, err := mysql.RunsImage(ctx, inst.Namespace, inst.ProjectID, image)
		if err != nil {
			return fmt.Errorf("read what the servers run: %w", err)
		}
		if runs {
			return s.recordMySQLRollout(ctx, inst.ProjectID, inst.MySQLVersion, version)
		}
	}
	return nil
}
