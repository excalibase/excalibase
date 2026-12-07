package engineproxy

import "strings"

// unconfinedSeccomp drops the engine's default seccomp profile, which refuses the user namespace rootless
// BuildKit makes (clone with CLONE_NEWUSER, without CAP_SYS_ADMIN).
const unconfinedSeccomp = "seccomp=unconfined"

// gvisorRuntime is the one runtime a container without a seccomp profile may name: gVisor applies its own filter.
const gvisorRuntime = "runsc"

// buildKitContainer is the name dockerbuilds gives an app build's BuildKit step: the container prefix, "build-",
// the build's id (the BuildLabel every step carries) and the step's name. Only that step needs the exemption.
func buildKitContainer(prefix string, labels map[string]string) string {
	return prefix + "build-" + labels[BuildLabel] + "-buildkit"
}

// admitsUnconfinedSeccomp is whether this create may carry unconfinedSeccomp: the BuildKit step of an app build
// (the labels every such step carries, the caller's own word, and the name only that step has) that names the
// gVisor runtime, which checkRuntime has admitted. The runtime is the rule that holds against a hostile caller:
// under runsc the sandbox, not the engine's profile, stands between the step and the host. That the engine's
// "runsc" is gVisor is the handler's check (gvisor_runtime.go), as it needs the engine.
func (p Policy) admitsUnconfinedSeccomp(name string, labels map[string]string, hostConfig map[string]any) bool {
	runtime, _ := hostConfig["Runtime"].(string)
	return runtime == gvisorRuntime && labels[componentLabel] == appBuildComponent && labels[BuildLabel] != "" &&
		name == buildKitContainer(p.ContainerPrefix, labels)
}

// checkSecurityOptOwner is the check of HostConfig.SecurityOpt: checkSecurityOpt's, and unconfinedSeccomp too
// where admitsUnconfinedSeccomp says so.
func (p Policy) checkSecurityOptOwner(name string, labels map[string]string, hostConfig map[string]any) error {
	if isUnset(hostConfig["SecurityOpt"]) {
		return nil
	}
	return checkSecurityOptions(hostConfig["SecurityOpt"], p.admitsUnconfinedSeccomp(name, labels, hostConfig))
}

// asksForUnconfinedSeccomp is whether a create body that passed CheckCreate drops the engine's seccomp profile.
func asksForUnconfinedSeccomp(options []string) bool {
	for _, option := range options {
		if strings.EqualFold(option, unconfinedSeccomp) {
			return true
		}
	}
	return false
}
