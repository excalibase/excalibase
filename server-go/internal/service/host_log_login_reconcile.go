package service

import (
	"context"
	"fmt"
	"log"

	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// HostLogLoginReport is one pass of ReconcileHostLogLogins.
type HostLogLoginReport struct {
	Updated int
	Failed  []error
}

// ReconcileHostLogLogins has every running single-host Postgres made before name the login in its log lines
// (EXC-1207), with a reload and no restart. A paused one is reached by a later pass.
func (s *ProvisioningService) ReconcileHostLogLogins(ctx context.Context) HostLogLoginReport {
	var report HostLogLoginReport
	if s.dockerClient == nil {
		return report
	}
	instances, err := s.store.FindAll()
	if err != nil {
		report.Failed = append(report.Failed, fmt.Errorf(listProjectsFailed, err))
		return report
	}
	docker := provisioner.NewDockerPostgreSQLProvisioner(s.dockerClient)
	for _, inst := range instances {
		if !hostPostgresRunning(inst) {
			continue
		}
		updated, err := docker.SetLogLinePrefix(ctx, inst.Namespace)
		if err != nil {
			report.Failed = append(report.Failed, fmt.Errorf(errProjectFmt, inst.ProjectID, err))
		}
		if updated {
			report.Updated++
		}
	}
	return report
}

func logHostLogLogins(report HostLogLoginReport) {
	for _, failure := range report.Failed {
		log.Printf("ERROR: log login reconcile: %v", failure)
	}
	if report.Updated > 0 {
		log.Printf("log login reconcile: %d database(s) now name the login in their log lines", report.Updated)
	}
}
