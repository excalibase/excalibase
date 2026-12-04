package service

import (
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// publicSpecs is every public Service the project has: one per protocol.
func (s *DBEndpointService) publicSpecs(inst *domain.DatabaseInstance, port, mongoPort int) []k8s.PublicDBServiceSpec {
	if inst.DBType == domain.MySQL {
		return []k8s.PublicDBServiceSpec{s.mysqlServiceSpec(inst, port)}
	}
	specs := []k8s.PublicDBServiceSpec{{
		Name:             publicServiceName(inst),
		Port:             port,
		ReadWriteService: inst.Infra.PostgresService("rw"),
		SharedIPKey:      s.sharedIPKey,
		ProjectID:        inst.ProjectID,
	}}
	if mongoPort == 0 {
		return specs
	}
	// The gateway is a container in the very same pod, so this Service
	// selects the same primary and differs only in the port it forwards to.
	return append(specs, k8s.PublicDBServiceSpec{
		Name:             domain.DBEndpointMongoServiceName(inst.ProjectID),
		Port:             mongoPort,
		TargetPort:       config.DocumentDBGatewayPort,
		PortName:         "documentdb",
		ReadWriteService: inst.Infra.PostgresService("rw"),
		SharedIPKey:      s.sharedIPKey,
		ProjectID:        inst.ProjectID,
	})
}
