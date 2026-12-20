//go:build integration

package handler

import (
	"os"
	"strconv"
	"testing"
)

// denoRuntimeLimitBytes is the memory limit the integration tests tell the
// Deno runtime it runs under. The cluster does the same: the Deployment hands
// the container's own limits.memory to EXCALIBASE_MEMORY_LIMIT_BYTES
// (internal/k8s/deno_runtime.go runtimeSettingsEnv, deno-server/k8s/
// deployment-shared.yaml), and the Docker runtime passes the app's limit
// (internal/dockerapps/function_runtime.go functionEnv). The runtime has no
// default and refuses to start without it, so a harness that leaves it out
// tests nothing. 256 MiB is the STANDARD tier's limit (denoTierResources).
const denoRuntimeLimitBytes int64 = 256 << 20

// denoRuntimeEnv is the environment of a locally started runtime: the memory
// limit the platform always sets, then the caller's own variables, which win.
func denoRuntimeEnv(extra ...string) []string {
	env := []string{"EXCALIBASE_MEMORY_LIMIT_BYTES=" + strconv.FormatInt(denoRuntimeLimitBytes, 10)}
	return append(env, extra...)
}

// denoRequiredEnv is set by CI. A runner without Deno must make the runtime
// tests fail there, not skip them: EXC-1054 left them skipped (green) for
// weeks while they were broken. A developer without Deno still skips.
const denoRequiredEnv = "EXCALIBASE_REQUIRE_DENO"

// skipWithoutDeno ends the test when there is no Deno binary: a skip locally,
// a failure where CI says Deno is required.
func skipWithoutDeno(t *testing.T, found string) {
	t.Helper()
	if found != "" {
		return
	}
	if os.Getenv(denoRequiredEnv) != "" {
		t.Fatalf("deno binary not found, and %s says this run must have it", denoRequiredEnv)
	}
	t.Skip("deno binary not found")
}
