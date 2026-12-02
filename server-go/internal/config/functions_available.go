package config

const provisionerModeDocker = "docker"

// FunctionsAvailable is whether this install offers edge functions: Kubernetes runs a runtime per
// project, and a single host has one only when the operator names it with DENO_RUNTIME_URL (EXC-965).
func (c AppConfig) FunctionsAvailable() bool {
	return c.ProvisionerMode != provisionerModeDocker || c.DenoRuntimeURLEnv != ""
}
