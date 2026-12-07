package engineproxy

import "regexp"

// loopbackPin is a hosts entry in the engine's older spelling, name:address, that sends a host name to the
// container's own loopback.
var loopbackPin = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?:(127\.0\.0\.1|::1)$`)

// checkExtraHosts admits hosts entries only where each pins a name to the container's own loopback, as an
// app build's steps do for the blocked registries (EXC-677). Any other address, host-gateway among them,
// could name the host or another container to a tenant.
func checkExtraHosts(_ Policy, value any) error {
	entries, err := stringList("ExtraHosts", value)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !loopbackPin.MatchString(entry) {
			return refuse("HostConfig.ExtraHosts %q is not a name pinned to 127.0.0.1 or ::1", entry)
		}
	}
	return nil
}

// appBuildComponent is the component label of an app build's steps (dockerbuilds).
const appBuildComponent = "app-build"

// checkExtraHostsOwner keeps hosts entries to an app build's steps, by the labels every such step carries.
// The labels are the caller's word, so this narrows who uses the field; what an entry may say is checkExtraHosts.
func checkExtraHostsOwner(labels map[string]string, hostConfig map[string]any) error {
	if isUnset(hostConfig["ExtraHosts"]) {
		return nil
	}
	if labels[componentLabel] != appBuildComponent || labels[BuildLabel] == "" {
		return refuse("HostConfig.ExtraHosts may be set only on an app build's step")
	}
	return nil
}
