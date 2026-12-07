package engineproxy

// unconfinedSeccomp drops the engine's default seccomp profile, which refuses the user namespace rootless
// BuildKit makes (clone with CLONE_NEWUSER, without CAP_SYS_ADMIN).
const unconfinedSeccomp = "seccomp=unconfined"

// gvisorRuntime is the one runtime a container without a seccomp profile may name: gVisor applies its own filter.
const gvisorRuntime = "runsc"

// admitsUnconfinedSeccomp is whether this create may carry unconfinedSeccomp: an app build's step (the labels every
// such step carries, the caller's own word) that names the gVisor runtime, which checkRuntime has admitted.
// The runtime is the rule that holds against a hostile caller: under runsc the sandbox, not the engine's profile,
// stands between the step and the host.
func admitsUnconfinedSeccomp(labels map[string]string, hostConfig map[string]any) bool {
	runtime, _ := hostConfig["Runtime"].(string)
	return runtime == gvisorRuntime && labels[componentLabel] == appBuildComponent && labels[BuildLabel] != ""
}
