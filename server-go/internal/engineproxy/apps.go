package engineproxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// The calls Containers (app hosting) makes on a single host (EXC-575, ADR
// 0039): per-project networks and disks under their prefixes, the edge joined
// to a project network, and reads of managed containers only.

var (
	networkPath = regexp.MustCompile(`^/networks/` + ref + `(/connect|/disconnect)?$`)
	volumePath  = regexp.MustCompile(`^/volumes/` + ref + `$`)
)

// AppServiceDomain holds the one name each app answers to on its project
// network, <app>.apps.internal; apps search it, so the bare name resolves as a
// Service name does on Kubernetes. The dot keeps it off every container name.
const AppServiceDomain = "apps.internal"

// serviceAlias is one DNS label under AppServiceDomain.
var serviceAlias = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,61}[a-z0-9])?\.` + regexp.QuoteMeta(AppServiceDomain) + `$`)

// checkServiceAlias admits endpoint settings naming exactly one service alias
// that is not one of the edge's platform hosts, and nothing else.
func (p Policy) checkServiceAlias(endpoint any) error {
	settings, ok := endpoint.(map[string]any)
	if !ok {
		return refuse("network endpoint settings must be an object")
	}
	for field, value := range settings {
		if field != aliasesField && !isZero(value) {
			return refuse("network endpoint %s may not be set", field)
		}
	}
	aliases, _ := settings["Aliases"].([]any)
	if len(aliases) != 1 {
		return refuse("an app may carry exactly one service name")
	}
	name, _ := aliases[0].(string)
	label, _, _ := strings.Cut(name, ".")
	if !serviceAlias.MatchString(name) || strings.HasPrefix(label, p.ContainerPrefix) || p.isEdgeAlias(name) {
		return refuse("service name %q is not one an app may carry", name)
	}
	return nil
}

// isEdgeAlias compares as DNS does, without case.
func (p Policy) isEdgeAlias(name string) bool {
	for _, alias := range p.EdgeAliases {
		if strings.EqualFold(alias, name) {
			return true
		}
	}
	return false
}

// bridgeIsolate is netavark's option keeping a Podman bridge from routing to
// the other bridges; Docker isolates bridges without it.
const bridgeIsolate = "isolate"

// networkCreateFields are the fields a project network may set; any other
// field must be absent or zero, so no IPAM, driver option or scope gets through.
var networkCreateFields = map[string]func(Policy, any) error{
	"Name":           allow, // checked by CheckNetworkCreate
	"Labels":         allow, // checked by CheckNetworkCreate
	"Internal":       allow,
	"CheckDuplicate": allow,
	"Driver": func(_ Policy, value any) error {
		if driver, _ := value.(string); driver != "bridge" {
			return refuse("network Driver %q is not allowed; only bridge", driver)
		}
		return nil
	},
	"Options": func(_ Policy, value any) error {
		options, _ := value.(map[string]any)
		for key, option := range options {
			// checkProjectBridge reads the name.
			allowed := key == bridgeNameOption || (key == bridgeIsolate && option == "true") || (isGatewayMode(key) && option == gatewayIsolated)
			if !allowed {
				return refuse("network Options %s=%v may not be set; only isolate=true or %s=%s", key, option, gatewayModeIPv4, gatewayIsolated)
			}
		}
		return nil
	},
}

// gatewayModeIPv4=isolated (Docker 28+) leaves an internal network's bridge with
// no address on the host, so nothing on it reaches the host's own services (EXC-671);
// the IPv6 option does the same where the daemon enables IPv6 by default (EXC-676).
const (
	gatewayModeIPv4 = "com.docker.network.bridge.gateway_mode_ipv4"
	gatewayModeIPv6 = "com.docker.network.bridge.gateway_mode_ipv6"
	gatewayIsolated = "isolated"
)

func isGatewayMode(key string) bool { return key == gatewayModeIPv4 || key == gatewayModeIPv6 }

// checkIsolatedGateway admits the isolated gateway only on an internal network, where it means "no route anywhere".
func checkIsolatedGateway(create map[string]any) error {
	options, _ := create["Options"].(map[string]any)
	for key := range options {
		if isGatewayMode(key) && create["Internal"] != true {
			return refuse("network Options %s may be set only on an internal network", key)
		}
	}
	return nil
}

// CheckNetworkCreate admits a managed bridge network named under the network prefix.
func (p Policy) CheckNetworkCreate(body []byte) error {
	var create map[string]any
	if err := json.Unmarshal(body, &create); err != nil {
		return refuse("network create body: %v", err)
	}
	if err := checkSpelling("network create", create, networkCreateNames...); err != nil {
		return err
	}
	name, _ := create["Name"].(string)
	if !p.underNetworkPrefix(name) {
		return refuse("network name %q must start with %q", name, p.NetworkPrefix)
	}
	if err := p.requireManagedLabel("network", create["Labels"]); err != nil {
		return err
	}
	if err := p.checkFunctionNetworkLabel(name, create["Labels"]); err != nil {
		return err
	}
	if err := p.checkEgressPortsLabel(name, create["Labels"]); err != nil {
		return err
	}
	if err := checkFields("network create", create, networkCreateFields, p); err != nil {
		return err
	}
	if err := checkIsolatedGateway(create); err != nil {
		return err
	}
	return p.checkProjectBridge(name, create)
}

// checkFunctionNetworkLabel keeps the function-runtime label and the function network name together:
// a join is admitted on the label, so a network that has one without the other is never made.
func (p Policy) checkFunctionNetworkLabel(name string, raw any) error {
	labels, _ := raw.(map[string]any)
	named := p.isFunctionNetwork(name)
	labeled := labels[componentLabel] == ComponentFunctionRuntime
	if named != labeled {
		return refuse("network %q: the %s=%s label and a name under %s%s go together", name, componentLabel, ComponentFunctionRuntime, p.NetworkPrefix, FunctionNetworkPrefix)
	}
	return nil
}

func (p Policy) isFunctionNetwork(name string) bool {
	prefix := p.NetworkPrefix + FunctionNetworkPrefix
	return p.NetworkPrefix != "" && strings.HasPrefix(name, prefix) && len(name) > len(prefix)
}

// checkProjectBridge: a bridge name is only ever the network's own, and under the fence a
// network with a route or a host address has one. Only an internal network with an isolated
// gateway has nothing for the firewall to guard, and the builds' proxy polices itself.
func (p Policy) checkProjectBridge(name string, create map[string]any) error {
	options, _ := create["Options"].(map[string]any)
	bridge, named := options[bridgeNameOption]
	own := p.bridgeNameFor(name, stringLabels(create["Labels"]))
	if named {
		if bridge != own {
			return refuse("network Options on %q may name the bridge %q alone, not %v", name, own, bridge)
		}
		return nil
	}
	if !p.FenceProjectBridges || name == p.NetworkPrefix+BuildEgressNetwork {
		return nil
	}
	if create["Internal"] == true && options[gatewayModeIPv4] == gatewayIsolated && options[gatewayModeIPv6] == gatewayIsolated {
		return nil
	}
	return refuse("network %q must name the bridge %q, which the host firewall guards", name, own)
}

// CheckNetworkConnect admits joining a container with no endpoint settings:
// an alias or a fixed address would answer for something else on the network.
// The one exception is the edge, under the platform's own hostnames (EXC-608).
func (p Policy) CheckNetworkConnect(body []byte) error {
	var member map[string]any
	if err := json.Unmarshal(body, &member); err != nil {
		return refuse(memberBodyError, err)
	}
	if err := checkSpelling(connectWhat, member, connectNames...); err != nil {
		return err
	}
	endpoint, aliased := member["EndpointConfig"]
	if !aliased || isZero(endpoint) {
		_, err := networkMember(body, false)
		return err
	}
	if container, _ := member["Container"].(string); container == "" || container != p.EdgeContainer {
		return refuse("network EndpointConfig may be set only for the edge")
	}
	if err := checkObjectSpelling(endpointWhat, endpoint, endpointNames); err != nil {
		return err
	}
	if err := p.checkEdgeEndpoint(endpoint); err != nil {
		return err
	}
	_, err := networkMember(withoutEndpoint(body), false)
	return err
}

// withoutEndpoint is a connect body with its endpoint settings removed, once CheckNetworkConnect admitted them.
func withoutEndpoint(body []byte) []byte {
	var member map[string]any
	if json.Unmarshal(body, &member) != nil {
		return body
	}
	if _, ok := member["EndpointConfig"]; !ok {
		return body
	}
	delete(member, "EndpointConfig")
	rest, err := json.Marshal(member)
	if err != nil {
		return body
	}
	return rest
}

// checkEdgeEndpoint admits endpoint settings that only name aliases, each one of EdgeAliases.
func (p Policy) checkEdgeEndpoint(endpoint any) error {
	settings, ok := endpoint.(map[string]any)
	if !ok {
		return refuse("network EndpointConfig must be an object")
	}
	for field, value := range settings {
		if field != aliasesField && !isZero(value) {
			return refuse("network EndpointConfig %s may not be set", field)
		}
	}
	aliases, ok := settings["Aliases"].([]any)
	if !ok || len(aliases) == 0 {
		return refuse("network EndpointConfig may only name aliases")
	}
	for _, alias := range aliases {
		name, _ := alias.(string)
		if !slices.Contains(p.EdgeAliases, name) {
			return refuse("the edge may not answer to %v on a project network", alias)
		}
	}
	return nil
}

// networkMember reads the container a connect or disconnect names; besides it
// only a disconnect's Force may be set.
func networkMember(body []byte, allowForce bool) (string, error) {
	var member map[string]any
	if err := json.Unmarshal(body, &member); err != nil {
		return "", refuse(memberBodyError, err)
	}
	names := connectNames
	if allowForce {
		names = disconnectNames
	}
	if err := checkSpelling("network member", member, names...); err != nil {
		return "", err
	}
	container, _ := member["Container"].(string)
	if container == "" {
		return "", refuse("a network connect or disconnect names a container")
	}
	for field, value := range member {
		switch {
		case field == "Container", isZero(value):
		case field == "Force" && allowForce:
		default:
			return "", refuse("network %s may not be set", field)
		}
	}
	return container, nil
}

var volumeCreateFields = map[string]func(Policy, any) error{
	"Name":   allow, // checked by CheckVolumeCreate
	"Labels": allow, // checked by CheckVolumeCreate
	"Driver": func(_ Policy, value any) error {
		if driver, _ := value.(string); driver != "local" {
			return refuse("volume Driver %q is not allowed; only local", driver)
		}
		return nil
	},
	"DriverOpts": allow, // pinned by checkAppDiskOpts
}

// CheckVolumeCreate admits a plain local volume named under the volume prefix.
func (p Policy) CheckVolumeCreate(body []byte) error {
	var create map[string]any
	if err := json.Unmarshal(body, &create); err != nil {
		return refuse("volume create body: %v", err)
	}
	if err := checkSpelling("volume create", create, volumeCreateNames...); err != nil {
		return err
	}
	name, _ := create["Name"].(string)
	if err := p.checkVolumeName(name); err != nil {
		return err
	}
	if err := p.requireManagedLabel("volume", create["Labels"]); err != nil {
		return err
	}
	if err := requireVolumeOwner(create["Labels"]); err != nil {
		return err
	}
	if err := p.checkAppDiskOpts(name, create); err != nil {
		return err
	}
	return checkFields("volume create", create, volumeCreateFields, p)
}

// isAppDiskCreate: the volume's labels name an app and no build, as every app disk's do. An app build's
// work volume names both and is scratch space, not a disk.
func isAppDiskCreate(create map[string]any) bool {
	labels, _ := create["Labels"].(map[string]any)
	app, _ := labels[AppDiskLabel].(string)
	build, _ := labels[BuildLabel].(string)
	return app != "" && build == ""
}

// checkAppDiskOpts: with a disk root an app disk is a bind of its own directory there, with nothing
// else set; without one, or for any other volume, no driver options are admitted at all. A disk that
// named another device (or none) would be an executable disk, or the host's own files.
func (p Policy) checkAppDiskOpts(name string, create map[string]any) error {
	opts, set := create["DriverOpts"]
	if p.AppDiskRoot == "" && p.RequireAppDiskRoot && isAppDiskCreate(create) {
		return refuse("an app disk needs the noexec app disk root (PROXY_APP_DISK_ROOT; run deploy/single-host/app-disk-root.sh)")
	}
	pinned := p.AppDiskRoot != "" && isAppDiskCreate(create)
	if !pinned {
		if set && !isZero(opts) {
			return refuse("a volume takes no driver options")
		}
		return nil
	}
	got, _ := opts.(map[string]any)
	want := map[string]any{"type": "none", "o": "bind", "device": p.AppDiskRoot + "/" + name}
	if len(got) != len(want) {
		return refuse("an app disk is a bind of %s/%s and sets nothing more", p.AppDiskRoot, name)
	}
	for key, value := range want {
		if got[key] != value {
			return refuse("an app disk is a bind of %s/%s and sets nothing more", p.AppDiskRoot, name)
		}
	}
	return nil
}

func checkFields(what string, body map[string]any, fields map[string]func(Policy, any) error, p Policy) error {
	for field, value := range body {
		check, known := fields[field]
		if !known {
			// SDKs send an empty IPAM object; a struct's zero fields are not a data map's entries.
			if isZero(value) {
				continue
			}
			return refuse("%s field %s may not be set", what, field)
		}
		if !isUnset(value) {
			if err := check(p, value); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p Policy) requireManagedLabel(what string, raw any) error {
	labels, _ := raw.(map[string]any)
	if labels[p.ManagedLabel] != "true" {
		return refuse("%s must carry the label %s=true", what, p.ManagedLabel)
	}
	return nil
}

// checkFunctionCaller admits the function caller on a function runtime's own network alone: the name
// is the runtime's and the network carries the managed and function-runtime labels, which only the
// engine's own runtime creates. A network the engine cannot read is not admitted; one that is gone is
// refused on a join and forwarded on a leave, where the engine's answer says so.
func (h *Handler) checkFunctionCaller(ctx context.Context, network string, disconnect bool) error {
	p := h.policy
	if !p.isFunctionNetwork(network) {
		return refuse("%s may join only function runtime networks, not %q", p.FunctionCaller, network)
	}
	var found struct{ Labels map[string]string }
	err := h.inspect(ctx, "/networks/"+url.PathEscape(network), &found)
	if errors.Is(err, errNoSuchThing) && disconnect {
		return nil
	}
	if errors.Is(err, errNoSuchThing) {
		return refuse("%s may join only function runtime networks, and %q does not exist", p.FunctionCaller, network)
	}
	if err != nil {
		return fmt.Errorf("read network %q: %w", network, err)
	}
	if found.Labels[p.ManagedLabel] != "true" || found.Labels[componentLabel] != ComponentFunctionRuntime {
		return refuse("%s may join only function runtime networks, and %q is not one", p.FunctionCaller, network)
	}
	return nil
}

func (p Policy) underNetworkPrefix(name string) bool {
	return p.NetworkPrefix != "" && strings.HasPrefix(name, p.NetworkPrefix) && len(name) > len(p.NetworkPrefix)
}

// checkManagedFilter admits a list only when the engine is asked to filter it
// to managed objects, in either form the API accepts for a label filter.
func checkManagedFilter(query url.Values, label string) error {
	raw := query["filters"]
	if len(raw) != 1 {
		return refuse("a list must carry exactly one filter naming %s=true", label)
	}
	// Only to refuse twins: the engine reads the query as sent.
	if _, err := canonicalBody([]byte(raw[0])); err != nil {
		return refuse("list filters: %v", err)
	}
	var filters map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw[0]), &filters); err != nil {
		return refuse("list filters: %v", err)
	}
	want := label + "=true"
	var asList []string
	if json.Unmarshal(filters["label"], &asList) == nil && slices.Contains(asList, want) {
		return nil
	}
	var asSet map[string]bool
	if json.Unmarshal(filters["label"], &asSet) == nil && asSet[want] {
		return nil
	}
	return refuse("a list must be filtered to %s", want)
}

// authorizeApps decides the app-hosting calls; handled is false for any other path.
func (h *Handler) authorizeApps(r *http.Request, api string) (handled bool, err error) {
	switch {
	case api == infoPath:
		return true, methodOnly(r, http.MethodGet)
	case api == "/containers/json" && r.Method == http.MethodGet:
		return true, checkManagedFilter(r.URL.Query(), h.policy.ManagedLabel)
	case api == "/networks/create":
		if err := methodOnly(r, http.MethodPost); err != nil {
			return true, err
		}
		return true, h.checkBody(r, h.policy.CheckNetworkCreate)
	case api == "/networks":
		if err := methodOnly(r, http.MethodGet); err != nil {
			return true, err
		}
		return true, checkManagedFilter(r.URL.Query(), h.policy.ManagedLabel)
	case api == "/volumes/create":
		if err := methodOnly(r, http.MethodPost); err != nil {
			return true, err
		}
		return true, h.checkBody(r, h.policy.CheckVolumeCreate)
	case api == "/volumes":
		if err := methodOnly(r, http.MethodGet); err != nil {
			return true, err
		}
		return true, checkManagedFilter(r.URL.Query(), h.policy.ManagedLabel)
	}
	if match := networkPath.FindStringSubmatch(api); match != nil {
		return true, h.authorizeNetwork(r, match[1], match[2])
	}
	if match := volumePath.FindStringSubmatch(api); match != nil {
		if r.Method != http.MethodGet && r.Method != http.MethodDelete {
			return true, refuse("%s /volumes/{name} is not a call provisioning makes", r.Method)
		}
		if err := h.policy.checkVolumeName(match[1]); err != nil {
			return true, err
		}
		if r.Method == http.MethodDelete {
			return true, h.requireMarkerOrphaned(r.Context(), match[1])
		}
		return true, nil
	}
	return false, nil
}

func (h *Handler) authorizeNetwork(r *http.Request, name, action string) error {
	if !h.policy.underNetworkPrefix(name) {
		return refuse("network %q is not a project network", name)
	}
	switch {
	case action == "" && (r.Method == http.MethodGet || r.Method == http.MethodDelete):
		return nil
	case action == "/connect" && r.Method == http.MethodPost:
		return h.checkBody(r, func(body []byte) error { return h.checkMember(r, name, body, false) })
	case action == "/disconnect" && r.Method == http.MethodPost:
		return h.checkBody(r, func(body []byte) error { return h.checkMember(r, name, body, true) })
	}
	return refuse("%s /networks/{name}%s is not a call provisioning makes", r.Method, action)
}

// checkMember admits the named edge or a managed container, and nothing else.
func (h *Handler) checkMember(r *http.Request, network string, body []byte, disconnect bool) error {
	if !disconnect {
		if rejoin, err := h.checkAppRejoin(r, network, body); rejoin || err != nil {
			return err
		}
		named, err := h.checkOwnName(r, network, body)
		if err != nil {
			return err
		}
		if !named {
			if err := h.policy.CheckNetworkConnect(body); err != nil {
				return err
			}
		}
		body = withoutEndpoint(body)
	}
	container, err := networkMember(body, disconnect)
	if err != nil {
		return err
	}
	if h.policy.EdgeContainer != "" && container == h.policy.EdgeContainer {
		return nil
	}
	if h.policy.FunctionCaller != "" && container == h.policy.FunctionCaller {
		return h.checkFunctionCaller(r.Context(), network, disconnect)
	}
	if !disconnect {
		if err := h.checkBuildEgressMember(r, network, container); err != nil {
			return err
		}
	}
	return h.requireManaged(r.Context(), container)
}

// checkBuildEgressMember keeps the builds' egress network to the builds' proxy.
func (h *Handler) checkBuildEgressMember(r *http.Request, network, container string) error {
	if !h.policy.FenceProjectBridges || network != h.policy.NetworkPrefix+BuildEgressNetwork {
		return nil
	}
	found, err := h.inspectGuarded(r.Context(), container)
	if err != nil {
		return err
	}
	if len(found.Config.Entrypoint) == 0 || found.Config.Entrypoint[0] != BuildEgressEntrypoint {
		return refuse(buildEgressAlone, network)
	}
	return nil
}

// appNameLabel names an app on a container: its service name is that, under AppServiceDomain.
const appNameLabel = "excalibase.app-name"

// engineDefaultMode is the mode Podman's Docker-compatible API reports for a container on any network.
const engineDefaultMode = "bridge"

// projectLabel names the project a container or a network belongs to.
const projectLabel = "excalibase.project"

// checkAppRejoin admits a managed app back on the network it runs on, under its own service
// name and no other, as a create admits it; a remade network takes every member off.
func (h *Handler) checkAppRejoin(r *http.Request, network string, body []byte) (bool, error) {
	var member map[string]any
	if err := json.Unmarshal(body, &member); err != nil {
		return false, refuse(memberBodyError, err)
	}
	endpoint, aliased := member["EndpointConfig"]
	name, _ := member["Container"].(string)
	if !aliased || isZero(endpoint) || name == "" || name == h.policy.EdgeContainer || h.policy.checkServiceAlias(endpoint) != nil {
		return false, nil
	}
	if err := checkSpelling(connectWhat, member, connectNames...); err != nil {
		return true, err
	}
	if err := checkObjectSpelling(endpointWhat, endpoint, endpointNames); err != nil {
		return true, err
	}
	found, err := h.inspectGuarded(r.Context(), name)
	if err != nil {
		return true, err
	}
	aliases, _ := endpoint.(map[string]any)["Aliases"].([]any)
	want := found.Config.Labels[appNameLabel] + "." + AppServiceDomain
	if found.Config.Labels[h.policy.ManagedLabel] != "true" || aliases[0] != want {
		return true, refuse("%s may rejoin only its own network under its own service name", name)
	}
	if network == h.policy.NetworkPrefix+BuildEgressNetwork {
		return true, refuse(buildEgressAlone, network)
	}
	own, err := h.onItsOwnNetwork(r.Context(), found, network)
	if err != nil {
		return true, err
	}
	if !own {
		return true, refuse("%s may rejoin only its own network under its own service name", name)
	}
	return true, nil
}

// onItsOwnNetwork reports whether an app's network is the one named. Docker reports the mode
// an app was created with, its network's name. Podman's Docker-compatible API reports "bridge"
// for any network, and an app a remake took off its network lists none; there the app's network
// is the managed one that carries the app's own project. Behind the host firewall (Docker) an app
// is on a bridge it was created on, so that mode names nothing and is not matched this way.
func (h *Handler) onItsOwnNetwork(ctx context.Context, app guardedContainer, network string) (bool, error) {
	if app.Host.NetworkMode == network {
		return true, nil
	}
	if app.Host.NetworkMode != engineDefaultMode || h.policy.FenceProjectBridges {
		return false, nil
	}
	project := app.Config.Labels[projectLabel]
	if project == "" || !h.policy.underNetworkPrefix(network) {
		return false, nil
	}
	var found struct{ Labels map[string]string }
	if err := h.inspect(ctx, "/networks/"+url.PathEscape(network), &found); err != nil {
		return false, err
	}
	return found.Labels[h.policy.ManagedLabel] == "true" && found.Labels[projectLabel] == project, nil
}

func methodOnly(r *http.Request, method string) error {
	if r.Method != method {
		return refuse("%s %s is not a call provisioning makes", r.Method, r.URL.Path)
	}
	return nil
}
