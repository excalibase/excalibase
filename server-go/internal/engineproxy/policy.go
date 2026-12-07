// Package engineproxy stands between provisioning and the Docker or Podman
// API socket. Holding the socket is root on a Docker host, so provisioning
// gets a proxy that forwards only the calls it makes, only against the
// containers it manages, and refuses any container that could reach the host.
package engineproxy

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// ManagedLabel is the label provisioning puts on every container it creates.
const ManagedLabel = "excalibase.managed"

// Policy is what a proxied container create may ask for.
type Policy struct {
	// ManagedLabel marks containers provisioning created; every container
	// call must target one, and every create must carry it as "true".
	ManagedLabel string
	// Networks are the networks a container may join by exact name.
	Networks []string
	// NetworkPrefix admits per-project networks; empty admits none.
	NetworkPrefix string
	// PortBindIPs are the host addresses a published port may bind.
	PortBindIPs []string
	// HostPorts are the host ports a create may name; any other is the
	// engine's choice.
	HostPorts HostPortRange
	// VolumePrefix is the name every named volume must start with, so a
	// container cannot mount the platform's own volumes. Empty admits only
	// anonymous volumes.
	VolumePrefix string
	// Runtimes are the OCI runtimes a container may ask for besides the default.
	Runtimes []string
	// ContainerPrefix is the name every created container must start with,
	// so a create cannot take a platform service's name.
	ContainerPrefix string
	// EdgeContainer is the one unmanaged container that may join and leave
	// project networks, to route to their apps; empty admits none.
	EdgeContainer string
	// FunctionCaller is the one unmanaged container, provisioning, that may join and leave the
	// per-project function runtime networks (FunctionNetworkPrefix) and no others (EXC-965); empty admits none.
	FunctionCaller string
	// EdgeAliases are the platform's hostnames the edge alone may answer to on a
	// project network, so apps reach api.<domain> through it (EXC-608).
	EdgeAliases []string
	// NetnsJoinImages are the digest-pinned images that may run in a managed
	// container's network namespace (netns_join.go); empty admits none.
	NetnsJoinImages []string
	// LimiterImages are the digest-pinned images that may hold NET_ADMIN, only in an
	// app container's network namespace, to cap its outbound bandwidth (limiter.go).
	LimiterImages []string
	// CDCNetwork is the network NATS listens on for CDC watchers (EXC-612);
	// only CDCImages, digest-pinned, may join it (cdc_network.go).
	CDCNetwork string
	CDCImages  []string
	// StatsContainers are the platform's own containers, by exact name, whose
	// stats and state host monitoring reads (stats.go).
	StatsContainers []string
	// AppDiskRoot is the host directory (as the engine sees it) that holds one directory per app disk,
	// on a mount that is noexec, nosuid and nodev: on Docker there is no per-mount noexec, so each disk
	// volume is a bind of its own directory there (EXC-844). Empty on Podman, which mounts the option.
	AppDiskRoot string
	// RequireAppDiskRoot refuses an app disk when no root is set: on Docker it would be an executable volume
	// (EXC-844). Set wherever the engine is Docker and volumes are admitted.
	RequireAppDiskRoot bool
	// TenantMembers are the platform's own containers, by exact name, that may reach a tenant
	// database across the tenants' shared bridge; the host firewall lets only them and the CDC
	// watchers through (members.go, EXC-683).
	TenantMembers []string
	// FenceProjectBridges admits a project network only where the host firewall covers it (EXC-687).
	FenceProjectBridges bool
	// ImageLoadMax is the largest image archive a load may carry (image_load.go); zero refuses every load.
	ImageLoadMax int64
	// BuiltImageRegistries are the names of the platform's registry of built images: a pull or a create naming
	// one is refused, as a built image is loaded and runs by its id alone (EXC-677).
	BuiltImageRegistries []string
}

// ComponentFunctionRuntime marks a project's function runtime and the network made for it.
const ComponentFunctionRuntime = "function-runtime"

// FunctionNetworkPrefix follows the network prefix in the name of every function runtime's own network.
const FunctionNetworkPrefix = "fn-"

// ErrRefused wraps every policy refusal.
var ErrRefused = errors.New("refused by the engine proxy")

func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrRefused, fmt.Sprintf(format, args...))
}

// hostConfigCheck validates one HostConfig field's non-zero value.
type hostConfigCheck func(p Policy, value any) error

// hostConfigFields lists every HostConfig field a create may set. Anything
// else must be absent or zero, so a field added to the API later is refused
// until someone decides it is safe.
var hostConfigFields = map[string]hostConfigCheck{
	"PortBindings":      checkPortBindings,
	"RestartPolicy":     allow,
	"Memory":            allow,
	"MemoryReservation": allow,
	"MemorySwap":        allow,
	"MemorySwappiness":  allow,
	"NanoCpus":          allow,
	"CpuShares":         allow,
	"CpuQuota":          allow,
	"CpuPeriod":         allow,
	"PidsLimit":         allow,
	"Ulimits":           allow,
	"ShmSize":           allow,
	"CapDrop":           allow,
	"CapAdd":            checkCapAdd,
	"Init":              allow,
	"ReadonlyRootfs":    allow,
	"AutoRemove":        allow,
	"Tmpfs":             allow,
	"ConsoleSize":       allow,
	"Binds":             checkBinds,
	"Mounts":            checkMounts,
	"NetworkMode":       checkNetworkMode,
	"Runtime":           checkRuntime,
	"SecurityOpt":       checkSecurityOpt,
	"LogConfig":         checkLogConfig,
	"IpcMode":           privateOnly("IpcMode", "private", "none", "shareable"),
	"CgroupnsMode":      privateOnly("CgroupnsMode", "private"),
	"UsernsMode":        checkUsernsMode,
	"DnsSearch":         exactly("DnsSearch", AppServiceDomain),
	"DnsOptions":        exactly("DnsOptions", "ndots:1"),
	"ExtraHosts":        checkExtraHosts,
}

func allow(Policy, any) error { return nil }

// CheckName decides whether a container may carry name.
func (p Policy) CheckName(name string) error {
	if !strings.HasPrefix(name, p.ContainerPrefix) || name == p.ContainerPrefix {
		return refuse("container name %q must start with %q", name, p.ContainerPrefix)
	}
	if p.monitoredPlatform(name) {
		return refuse("container name %q is a platform container's", name)
	}
	return nil
}

// renameSuffix is what a rename may give a container after the prefix: a
// project's database container or the one a major upgrade sets aside
// (EXC-668). No platform service is named like either.
var renameSuffix = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*-(postgres|documentdb|mysql)(-pre-(upgrade|recreate)-[a-z0-9-]+)?$`)

// recreateRun is the run id a recreate adds to the name it sets a container aside under.
var recreateRun = regexp.MustCompile(`^[a-z0-9]{6,20}$`)

// checkVolumesFrom admits one volumes-from: the container set aside by a recreate of this very container
// (EXC-683), so its replacement keeps the data, anonymous volumes included. Nothing else may take another
// container's volumes, and the set-aside name can only come from a rename of a managed container to this shape.
func checkVolumesFrom(name string, value any) error {
	entries, err := stringList("VolumesFrom", value)
	if err != nil {
		return err
	}
	if len(entries) != 1 {
		return refuse("HostConfig.VolumesFrom may name one container, the one set aside by a recreate")
	}
	run, ok := strings.CutPrefix(entries[0], name+"-pre-recreate-")
	if !ok || !recreateRun.MatchString(run) {
		return refuse("HostConfig.VolumesFrom %q is not the container a recreate of %s set aside", entries[0], name)
	}
	return nil
}

// CheckRename decides whether a managed container may be renamed to name.
func (p Policy) CheckRename(name string) error {
	if err := p.CheckName(name); err != nil {
		return err
	}
	if !renameSuffix.MatchString(strings.TrimPrefix(name, p.ContainerPrefix)) {
		return refuse("a container may be renamed only to a project database's name, not %q", name)
	}
	return nil
}

// CheckCreate decides whether a POST /containers/create may reach the engine.
func (p Policy) CheckCreate(name string, body []byte) error {
	if err := p.CheckName(name); err != nil {
		return err
	}
	var create struct {
		Image            string
		Entrypoint       any
		Cmd              any
		User             string
		Env              any
		WorkingDir       string
		Labels           map[string]string
		HostConfig       map[string]any
		NetworkingConfig struct {
			EndpointsConfig map[string]json.RawMessage
		}
	}
	if err := json.Unmarshal(body, &create); err != nil {
		return refuse("container create body: %v", err)
	}
	var fields map[string]any
	if err := json.Unmarshal(body, &fields); err != nil {
		return refuse("container create body: %v", err)
	}
	if err := checkCreateSpelling(fields); err != nil {
		return err
	}
	if create.Labels[p.ManagedLabel] != "true" {
		return refuse("container must carry the label %s=true", p.ManagedLabel)
	}
	if create.HostConfig == nil {
		return refuse("container create must send a HostConfig")
	}
	if err := p.CheckNotBuiltImageName(create.Image); err != nil {
		return err
	}
	if err := p.checkOnTheWildcard(create.HostConfig, create.NetworkingConfig.EndpointsConfig); err != nil {
		return err
	}
	if err := p.checkNetnsJoin(create.Image, create.HostConfig, create.NetworkingConfig.EndpointsConfig); err != nil {
		return err
	}
	if err := p.checkCDCNetwork(create.Image, create.Entrypoint, create.HostConfig, create.NetworkingConfig.EndpointsConfig); err != nil {
		return err
	}
	netAdmin, err := p.limiterGrant(limiterCreate{Image: create.Image, Entrypoint: create.Entrypoint, Cmd: create.Cmd,
		User: create.User, Labels: create.Labels, HostConfig: create.HostConfig, Fields: fields})
	if err != nil {
		return err
	}
	if err := p.checkHostConfig(name, create.Labels, create.HostConfig, netAdmin); err != nil {
		return err
	}
	return p.checkEndpoints(create.Image, create.HostConfig, create.NetworkingConfig.EndpointsConfig)
}

// checkHostConfig checks each HostConfig field of a create: CapAdd only for the egress limiter, VolumesFrom only
// for the container a recreate set aside, ExtraHosts only for an app build's step, and no seccomp profile only for
// an app build's step under gVisor (seccomp_unconfined.go).
func (p Policy) checkHostConfig(name string, labels map[string]string, hostConfig map[string]any, netAdmin bool) error {
	if err := checkExtraHostsOwner(labels, hostConfig); err != nil {
		return err
	}
	if err := p.checkSecurityOptOwner(name, labels, hostConfig); err != nil {
		return err
	}
	for field, value := range hostConfig {
		if field == "SecurityOpt" || (field == "CapAdd" && netAdmin) {
			continue
		}
		if field == "VolumesFrom" && !isUnset(value) {
			if err := checkVolumesFrom(name, value); err != nil {
				return err
			}
			continue
		}
		if err := p.checkHostConfigField(field, value); err != nil {
			return err
		}
	}
	return nil
}

// checkEndpoints admits only the networks a container may join, each with an endpoint that claims nothing.
func (p Policy) checkEndpoints(image string, hostConfig map[string]any, endpoints map[string]json.RawMessage) error {
	for network, endpoint := range endpoints {
		if !p.networkAllowed(network) && !p.cdcNetworkAdmitted(network, image) {
			return refuse("network %q is not one containers may join", network)
		}
		if err := p.checkEndpoint(network, endpoint, hostConfig, len(endpoints)); err != nil {
			return err
		}
	}
	return nil
}

// checkEndpoint refuses aliases, fixed addresses and the like: on a shared
// network an alias or a taken address answers for a platform service. On a
// project network an app may carry its one service name (checkServiceAlias).
// The name is admitted only on the one network the container runs on.
func (p Policy) checkEndpoint(network string, raw json.RawMessage, hostConfig map[string]any, endpoints int) error {
	var endpoint any
	if err := json.Unmarshal(raw, &endpoint); err != nil {
		return refuse("endpoint on %q: %v", network, err)
	}
	if isZero(endpoint) {
		return nil
	}
	mode, _ := hostConfig["NetworkMode"].(string)
	if endpoints == 1 && mode == network && p.underNetworkPrefix(network) && p.checkServiceAlias(endpoint) == nil {
		return nil
	}
	return refuse("endpoint settings on %q may not be set (aliases, addresses, links)", network)
}

// exactly admits a list holding only the one value given.
func exactly(field, want string) hostConfigCheck {
	return func(_ Policy, value any) error {
		list, _ := value.([]any)
		if len(list) == 1 && list[0] == want {
			return nil
		}
		return refuse("HostConfig.%s may only be [%s]", field, want)
	}
}

// unmaskingFields are refused whenever present: an empty list there is not
// "unset" but "unmask everything".
var unmaskingFields = []string{"MaskedPaths", "ReadonlyPaths"}

func (p Policy) checkHostConfigField(field string, value any) error {
	if value != nil && slices.Contains(unmaskingFields, field) {
		return refuse("HostConfig.%s may not be set", field)
	}
	if isUnset(value) {
		return nil
	}
	check, known := hostConfigFields[field]
	if !known {
		return refuse("HostConfig.%s may not be set", field)
	}
	return check(p, value)
}

// CheckExecCreate refuses an exec that asks for extended privileges or names a user. That only
// narrows what an exec picks: a create can still set User, and archive writes are not checked.
func CheckExecCreate(body []byte) error {
	exec, err := decodeSpelled("exec create", body, execNames...)
	if err != nil {
		return err
	}
	if !isZero(exec["Privileged"]) {
		return refuse("exec may not be Privileged")
	}
	if !isZero(exec["User"]) {
		return refuse("exec may not name a user; it runs as the container's configured user")
	}
	return nil
}

// checkOnTheWildcard refuses, under the fence, what no firewall rule covers: Docker's default
// bridge, however named or left unnamed, and the builds' network, which their proxy joins by a connect.
func (p Policy) checkOnTheWildcard(hostConfig map[string]any, endpoints map[string]json.RawMessage) error {
	if !p.FenceProjectBridges {
		return nil
	}
	mode, _ := hostConfig["NetworkMode"].(string)
	if mode == "bridge" || ((mode == "" || mode == "default") && len(endpoints) == 0) {
		return refuse("a container may not run on the engine's default bridge, which the host firewall does not guard")
	}
	buildEgress := p.NetworkPrefix + BuildEgressNetwork
	if _, joined := endpoints[buildEgress]; joined || mode == buildEgress {
		return refuse(buildEgressAlone, buildEgress)
	}
	return nil
}

func (p Policy) networkAllowed(network string) bool {
	if slices.Contains(p.Networks, network) {
		return true
	}
	return p.NetworkPrefix != "" && strings.HasPrefix(network, p.NetworkPrefix) && len(network) > len(p.NetworkPrefix)
}

func checkNetworkMode(p Policy, value any) error {
	mode, _ := value.(string)
	if mode == "default" || mode == "bridge" || mode == "none" || p.networkAllowed(mode) || p.netnsJoinAdmitted(mode) {
		return nil
	}
	return refuse("network mode %q is not one containers may use", mode)
}

// addableCapabilities: an app that drops ALL may still bind ports below 1024 and
// step down from root to its image's user; all are in Docker's default set.
var addableCapabilities = []string{"NET_BIND_SERVICE", "CHOWN", "DAC_OVERRIDE", "FOWNER", "SETUID", "SETGID"}

// capabilityName is ASCII only, so the proxy never leans on the engine's case folding.
var capabilityName = regexp.MustCompile(`^[A-Za-z_]+$`)

func checkCapAdd(_ Policy, value any) error {
	capabilities, err := stringList("CapAdd", value)
	if err != nil {
		return err
	}
	for _, capability := range capabilities {
		if !capabilityName.MatchString(capability) ||
			!slices.Contains(addableCapabilities, strings.TrimPrefix(strings.ToUpper(capability), "CAP_")) {
			return refuse("HostConfig.CapAdd %q is not allowed", capability)
		}
	}
	return nil
}

// list reads a field that must be a JSON array: Docker reads some (CapAdd,
// CapDrop) from a bare string too, which a check of the array alone would miss.
func list(field string, value any) ([]any, error) {
	entries, ok := value.([]any)
	if !ok {
		return nil, refuse("HostConfig.%s must be a list", field)
	}
	return entries, nil
}

// stringList is list with every entry a string.
func stringList(field string, value any) ([]string, error) {
	entries, err := list(field, value)
	if err != nil {
		return nil, err
	}
	values := make([]string, 0, len(entries))
	for _, entry := range entries {
		text, ok := entry.(string)
		if !ok {
			return nil, refuse("HostConfig.%s entry %v is not text", field, entry)
		}
		values = append(values, text)
	}
	return values, nil
}

func checkRuntime(p Policy, value any) error {
	runtime, _ := value.(string)
	if slices.Contains(p.Runtimes, runtime) {
		return nil
	}
	return refuse("HostConfig.Runtime %q is not allowed", runtime)
}

func checkPortBindings(p Policy, value any) error {
	bindings, ok := value.(map[string]any)
	if !ok {
		return refuse("HostConfig.PortBindings is malformed")
	}
	for port, list := range bindings {
		entries, _ := list.([]any)
		for _, entry := range entries {
			binding, _ := entry.(map[string]any)
			if err := onlyFields("port binding", binding, "HostIp", "HostPort"); err != nil {
				return err
			}
			hostIP, _ := binding["HostIp"].(string)
			if !slices.Contains(p.PortBindIPs, hostIP) {
				return refuse("port %s may not be published on %q", port, hostIP)
			}
			if hostPort, _ := binding["HostPort"].(string); hostPort != "" && !p.HostPorts.admits(hostPort) {
				return refuse("port %s may not take host port %s; only the tenant range is admitted", port, hostPort)
			}
		}
	}
	return nil
}

// checkBinds admits the policy's named volumes only: a source with a path
// separator or a leading dot is a host path.
func checkBinds(p Policy, value any) error {
	binds, err := stringList("Binds", value)
	if err != nil {
		return err
	}
	for _, bind := range binds {
		source, _, _ := strings.Cut(bind, ":")
		if source == "" || strings.ContainsAny(source, `/\`) || strings.HasPrefix(source, ".") {
			return refuse("bind %q is a host path; only named volumes may be mounted", bind)
		}
		if err := p.checkVolumeName(source); err != nil {
			return err
		}
		if err := checkBindOptions(bind); err != nil {
			return err
		}
	}
	return nil
}

// bindOptions are what a bind may say about itself: a disk a customer can write is noexec, nosuid and
// nodev, so a file on it cannot be run (EXC-844). Anything else, exec and suid and dev included, is refused.
var (
	bindOptionsAllowed  = map[string]bool{"rw": true, "ro": true, "noexec": true, "nosuid": true, "nodev": true}
	bindOptionsRequired = []string{"noexec", "nosuid", "nodev"}
)

// checkBindOptions reads the options of "name:/target:options". A bind with none is the engine's plain mount.
func checkBindOptions(bind string) error {
	parts := strings.SplitN(bind, ":", 3)
	if len(parts) < 3 {
		return nil
	}
	seen := map[string]bool{}
	for _, option := range strings.Split(parts[2], ",") {
		if !bindOptionsAllowed[option] {
			return refuse("bind %q has the option %q; only rw, ro, noexec, nosuid and nodev are admitted", bind, option)
		}
		seen[option] = true
	}
	for _, option := range bindOptionsRequired {
		if !seen[option] {
			return refuse("bind %q lacks the option %q; a bind that sets options sets noexec, nosuid and nodev", bind, option)
		}
	}
	return nil
}

// checkVolumeName admits a named volume only under the policy's prefix.
func (p Policy) checkVolumeName(name string) error {
	if p.VolumePrefix == "" || !strings.HasPrefix(name, p.VolumePrefix) || name == p.VolumePrefix {
		return refuse("volume %q is not one containers may mount", name)
	}
	return nil
}

func checkMounts(p Policy, value any) error {
	mounts, err := list("Mounts", value)
	if err != nil {
		return err
	}
	for _, entry := range mounts {
		mount, _ := entry.(map[string]any)
		if err := checkMountFields(mount); err != nil {
			return err
		}
		kind, _ := mount["Type"].(string)
		switch kind {
		case "tmpfs":
		case "volume":
			if source, _ := mount["Source"].(string); source != "" {
				if err := p.checkVolumeName(source); err != nil {
					return err
				}
			}
		default:
			return refuse("mount type %q is not allowed; only named volumes and tmpfs", kind)
		}
	}
	return nil
}

// mountFields are what a named volume or tmpfs mount may set; bind, image and cluster options
// may not, and a volume driver may not be named.
var mountFields = []string{"Type", "Source", "Target", "ReadOnly", "Consistency", "VolumeOptions", "TmpfsOptions"}

func checkMountFields(mount map[string]any) error {
	if err := onlyFields("mount", mount, mountFields...); err != nil {
		return err
	}
	volume, _ := mount["VolumeOptions"].(map[string]any)
	if !isZero(volume["DriverConfig"]) {
		return refuse("mount of %v sets a volume driver; only plain named volumes may be mounted", mount["Source"])
	}
	if err := onlyFields("mount VolumeOptions", volume, "NoCopy", "Labels"); err != nil {
		return err
	}
	tmpfs, _ := mount["TmpfsOptions"].(map[string]any)
	return onlyFields("mount TmpfsOptions", tmpfs, "SizeBytes", "Mode")
}

// checkSecurityOpt admits options that only tighten the container.
func checkSecurityOpt(_ Policy, value any) error {
	return checkSecurityOptions(value, false)
}

// checkSecurityOptions is checkSecurityOpt, and unconfinedSeccomp too where the create may carry it.
func checkSecurityOptions(value any, unconfinedAdmitted bool) error {
	options, err := stringList("SecurityOpt", value)
	if err != nil {
		return err
	}
	for _, option := range options {
		switch {
		case option == "no-new-privileges" || option == "no-new-privileges:true" || option == "no-new-privileges=true":
		case option == unconfinedSeccomp && unconfinedAdmitted:
		case option == unconfinedSeccomp:
			return refuse("HostConfig.SecurityOpt %q may be set only on an app build's step that runs under %s", option, gvisorRuntime)
		default:
			return refuse("HostConfig.SecurityOpt %q is not allowed", option)
		}
	}
	return nil
}

func checkLogConfig(_ Policy, value any) error {
	config, _ := value.(map[string]any)
	if err := onlyFields("HostConfig.LogConfig", config, "Type", "Config"); err != nil {
		return err
	}
	kind, _ := config["Type"].(string)
	if kind == "" || kind == "json-file" || kind == "local" || kind == "k8s-file" || kind == "journald" {
		return nil
	}
	return refuse("HostConfig.LogConfig type %q is not allowed", kind)
}

func privateOnly(field string, modes ...string) hostConfigCheck {
	return func(_ Policy, value any) error {
		mode, _ := value.(string)
		if slices.Contains(modes, mode) {
			return nil
		}
		return refuse("HostConfig.%s %q is not allowed", field, mode)
	}
}

// isUnset is isZero for a field the proxy does not admit: a map with any key is set there,
// as the engine reads Sysctls {"k": ""} as one sysctl.
func isUnset(value any) bool {
	if object, isObject := value.(map[string]any); isObject && len(object) > 0 {
		return false
	}
	return isZero(value)
}

// isZero reports a JSON value the engine treats as unset.
func isZero(value any) bool {
	switch typed := value.(type) {
	case nil:
		return true
	case bool:
		return !typed
	case float64:
		return typed == 0
	case string:
		return typed == ""
	case []any:
		return len(typed) == 0
	case map[string]any:
		for _, inner := range typed {
			if !isZero(inner) {
				return false
			}
		}
		return true
	}
	return false
}

// buildEgressAlone is the refusal for a network only the builds' proxy may join.
const buildEgressAlone = "network %q is the builds' proxy's alone"
