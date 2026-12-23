package service

import "github.com/excalibase/provisioning-poc/internal/domain"

// WireIdleActivity gives the sweep every reading of client work this
// installation can take from a project's own database.
func (s *ProvisioningService) WireIdleActivity(sweep *IdlePauseScheduler, counters DatabaseWorkCounters) {
	if mysql := s.MySQLWorkReader(); mysql != nil {
		sweep.SetEngineActivity(domain.MySQL, NewMySQLEngineActivity(mysql), counters)
	}
	if s.k8sClient != nil || s.dockerClient != nil {
		sweep.SetEngineActivityWhenDue(domain.PostgreSQL, postgresEngineActivity{svc: s, now: sweep.now}, counters)
	}
}
