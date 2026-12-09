package config

// MySQLCreationOn is whether new MySQL projects may be created: on Kubernetes
// only where the MOCO operator is installed, always on a single host, which
// runs its own MySQL.
func (c AppConfig) MySQLCreationOn() bool {
	return c.ProvisionerMode == provisionerModeDocker || c.MySQLEnabled
}
