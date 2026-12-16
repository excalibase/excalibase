package config

const provisionerModeDocker = "docker"

// FunctionsAvailable is whether this install offers edge functions: Kubernetes runs a runtime per
// project, and a single host has one when the operator names it with DENO_RUNTIME_URL or turns on
// DENO_RUNTIME_IMAGE and DENO_RUNTIME_SECRET, which run one per project (EXC-965). With those given but no gVisor
// functions answer 503 from the handler; they are not reported as unavailable.
func (c AppConfig) FunctionsAvailable() bool {
	return c.ProvisionerMode != provisionerModeDocker || c.DenoRuntimeURLEnv != "" ||
		c.FunctionRuntimeDockerOffered()
}
