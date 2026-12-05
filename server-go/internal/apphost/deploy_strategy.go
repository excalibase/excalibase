package apphost

import (
	"fmt"
	"slices"
)

// SameShape is true when two frozen configs ask the same of what is shared between an app's two slots: the
// Service ports, the policies and the route. The two slots share them, so a blue-green switch may only
// happen between versions that agree on them (EXC-918).
func SameShape(a, b DeployConfig) bool {
	return a.Port == b.Port && a.Internal == b.Internal && a.Egress == b.Egress &&
		slices.Equal(a.InternalPorts, b.InternalPorts) &&
		slices.Equal(referenceTargets(a.Env), referenceTargets(b.Env))
}

// referenceTargets lists what the env points at in the project's own services, sorted, so two orders compare equal.
func referenceTargets(env []EnvVar) []string {
	var targets []string
	for _, variable := range env {
		if variable.Kind == KindReference && variable.Reference != nil {
			targets = append(targets, fmt.Sprintf("%s=%s", variable.Name, variable.Reference.String()))
		}
	}
	slices.Sort(targets)
	return targets
}
