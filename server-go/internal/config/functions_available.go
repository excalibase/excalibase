package config

import (
	"slices"

	"github.com/excalibase/provisioning-poc/internal/features"
)

const provisionerModeDocker = "docker"

// FunctionsAvailable is whether this install offers edge functions: Kubernetes runs a runtime per
// project, and a single host has one when the operator names it with DENO_RUNTIME_URL or turns on
// FEATURE_FUNCTIONRUNTIMEDOCKER, which runs one per project (EXC-965). With that flag on but no gVisor
// functions answer 503 from the handler; they are not reported as unavailable.
func (c AppConfig) FunctionsAvailable() bool {
	return c.ProvisionerMode != provisionerModeDocker || c.DenoRuntimeURLEnv != "" ||
		slices.Contains(c.DarkFeatures, features.FunctionRuntimeDocker)
}
