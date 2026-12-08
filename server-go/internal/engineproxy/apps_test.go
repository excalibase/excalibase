package engineproxy

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func appsPolicy() Policy {
	policy := testPolicy()
	policy.EdgeContainer = "excalibase-edge"
	return policy
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// networkCreateBody is what the Docker SDK sends for a project network.
func networkCreateBody(t *testing.T, mutate func(map[string]any)) []byte {
	t.Helper()
	body := map[string]any{
		"Name": "excalibase-proj-p1", "Driver": "bridge", "Scope": "", "IPAM": nil,
		"Internal": true, "Attachable": false, "Ingress": false, "ConfigOnly": false, "ConfigFrom": nil,
		"Options": nil, "Labels": map[string]any{"excalibase.managed": "true"},
	}
	if mutate != nil {
		mutate(body)
	}
	return mustJSON(t, body)
}

func TestCheckNetworkCreateAllowsAProjectNetwork(t *testing.T) {
	policy := appsPolicy()
	for name, body := range map[string][]byte{
		"internal":          networkCreateBody(t, nil),
		"with egress":       networkCreateBody(t, func(b map[string]any) { b["Internal"] = false }),
		"isolated (podman)": networkCreateBody(t, func(b map[string]any) { b["Options"] = map[string]any{"isolate": "true"} }),
		// EXC-671: an internal network whose bridge has no address on the host, so nothing on it reaches the host.
		"no host address": networkCreateBody(t, func(b map[string]any) {
			b["Options"] = map[string]any{"com.docker.network.bridge.gateway_mode_ipv4": "isolated"}
		}),
		"no host address, either family": networkCreateBody(t, func(b map[string]any) {
			b["Options"] = map[string]any{"com.docker.network.bridge.gateway_mode_ipv4": "isolated",
				"com.docker.network.bridge.gateway_mode_ipv6": "isolated"}
		}),
		"default driver":     networkCreateBody(t, func(b map[string]any) { b["Driver"] = "" }),
		"old client dedupe":  networkCreateBody(t, func(b map[string]any) { b["CheckDuplicate"] = true }),
		"empty IPAM by SDKs": networkCreateBody(t, func(b map[string]any) { b["IPAM"] = map[string]any{"Driver": "", "Config": nil} }),
	} {
		if err := policy.CheckNetworkCreate(body); err != nil {
			t.Errorf("%s refused: %v", name, err)
		}
	}
}

// EXC-965: the function-runtime label and the function network name go together, so the label a
// join is checked on says where a network came from.
func TestCheckNetworkCreateTiesTheFunctionLabelToTheFunctionName(t *testing.T) {
	policy := appsPolicy()
	fnName := policy.NetworkPrefix + "fn-0123456789ab"
	labeled := map[string]any{policy.ManagedLabel: "true", componentLabel: ComponentFunctionRuntime}
	plain := map[string]any{policy.ManagedLabel: "true"}
	for name, tc := range map[string]struct {
		network string
		labels  map[string]any
		refused bool
	}{
		"a function network with its label":       {fnName, labeled, false},
		"a function network without its label":    {fnName, plain, true},
		"a function network of another component": {fnName, map[string]any{policy.ManagedLabel: "true", componentLabel: componentApp}, true},
		"a project network claiming the label":    {policy.NetworkPrefix + "p1", labeled, true},
		"a project network without it":            {policy.NetworkPrefix + "p1", plain, false},
	} {
		err := policy.CheckNetworkCreate(networkCreateBody(t, func(b map[string]any) { b["Name"], b["Labels"] = tc.network, tc.labels }))
		if (err != nil) != tc.refused {
			t.Errorf("%s: err = %v, refused = %v want %v", name, err, err != nil, tc.refused)
		}
	}
}

func TestCheckNetworkCreateRefuses(t *testing.T) {
	cases := map[string]struct {
		mutate func(map[string]any)
		want   string
	}{
		"a platform network": {func(b map[string]any) { b["Name"] = "excalibase-platform" }, "name"},
		"the bare prefix":    {func(b map[string]any) { b["Name"] = "excalibase-proj-" }, "name"},
		"no managed label":   {func(b map[string]any) { b["Labels"] = map[string]any{} }, "label"},
		"another driver":     {func(b map[string]any) { b["Driver"] = "macvlan" }, "Driver"},
		"a fixed subnet (IPAM)": {func(b map[string]any) {
			b["IPAM"] = map[string]any{"Config": []any{map[string]any{"Subnet": "10.203.250.0/28"}}}
		}, "IPAM"},
		"driver options": {func(b map[string]any) { b["Options"] = map[string]any{"com.docker.network.bridge.name": "eth0"} }, "Options"},
		"isolate off":    {func(b map[string]any) { b["Options"] = map[string]any{"isolate": "false"} }, "Options"},
		"a routed gateway": {func(b map[string]any) {
			b["Options"] = map[string]any{"com.docker.network.bridge.gateway_mode_ipv4": "routed"}
		}, "Options"},
		"no host address with egress": {func(b map[string]any) {
			b["Internal"] = false
			b["Options"] = map[string]any{"com.docker.network.bridge.gateway_mode_ipv4": "isolated"}
		}, "internal"},
		"no IPv6 host address with egress": {func(b map[string]any) {
			b["Internal"] = false
			b["Options"] = map[string]any{"com.docker.network.bridge.gateway_mode_ipv6": "isolated"}
		}, "internal"},
		"a routed IPv6 gateway": {func(b map[string]any) {
			b["Options"] = map[string]any{"com.docker.network.bridge.gateway_mode_ipv6": "routed"}
		}, "Options"},
		"swarm scope":   {func(b map[string]any) { b["Scope"] = "swarm" }, "Scope"},
		"ingress":       {func(b map[string]any) { b["Ingress"] = true }, "Ingress"},
		"config from":   {func(b map[string]any) { b["ConfigFrom"] = map[string]any{"Network": "excalibase-platform"} }, "ConfigFrom"},
		"ipv6":          {func(b map[string]any) { b["EnableIPv6"] = true }, "EnableIPv6"},
		"unknown field": {func(b map[string]any) { b["Future"] = "x" }, "Future"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			err := appsPolicy().CheckNetworkCreate(networkCreateBody(t, tc.mutate))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want a refusal naming %q", err, tc.want)
			}
		})
	}
}

// TestTheEdgeAloneAnswersToThePlatformsNamesOnAProjectNetwork pins EXC-608: the edge may join with the
// platform's hostnames as aliases, so apps reach api.<domain> through it; nothing else may take a name.
func TestTheEdgeAloneAnswersToThePlatformsNamesOnAProjectNetwork(t *testing.T) {
	policy := appsPolicy()
	policy.EdgeAliases = []string{"api.localhost", "studio.localhost"}
	aliased := func(container string, endpoint map[string]any) []byte {
		return mustJSON(t, map[string]any{"Container": container, "EndpointConfig": endpoint})
	}
	if err := policy.CheckNetworkConnect(aliased("excalibase-edge", map[string]any{"Aliases": []any{"api.localhost", "studio.localhost"}})); err != nil {
		t.Fatalf("the edge with the platform's names refused: %v", err)
	}
	for name, body := range map[string][]byte{
		"another container":   aliased("excalibase-app-x", map[string]any{"Aliases": []any{"api.localhost"}}),
		"a name not listed":   aliased("excalibase-edge", map[string]any{"Aliases": []any{"api.localhost", "postgres"}}),
		"an alias and an IP":  aliased("excalibase-edge", map[string]any{"Aliases": []any{"api.localhost"}, "IPAddress": "10.0.0.9"}),
		"an alias and a link": aliased("excalibase-edge", map[string]any{"Aliases": []any{"api.localhost"}, "Links": []any{"x:y"}}),
		"aliases not a list":  aliased("excalibase-edge", map[string]any{"Aliases": "api.localhost"}),
		"a non-string alias":  aliased("excalibase-edge", map[string]any{"Aliases": []any{7}}),
		"endpoint not a map":  aliased("excalibase-edge", nil),
	} {
		if name == "endpoint not a map" {
			body = []byte(`{"Container":"excalibase-edge","EndpointConfig":"x"}`)
		}
		if err := policy.CheckNetworkConnect(body); err == nil {
			t.Errorf("%s: connect allowed", name)
		}
	}
	policy.EdgeAliases = nil
	if err := policy.CheckNetworkConnect(aliased("excalibase-edge", map[string]any{"Aliases": []any{"api.localhost"}})); err == nil {
		t.Fatal("with no names listed the edge took one")
	}
}

func TestCheckNetworkConnectAllowsOnlyAnEmptyEndpoint(t *testing.T) {
	policy := appsPolicy()
	if err := policy.CheckNetworkConnect(mustJSON(t, map[string]any{"Container": "excalibase-edge"})); err != nil {
		t.Fatalf("plain connect refused: %v", err)
	}
	for name, body := range map[string]map[string]any{
		"an alias":      {"Container": "excalibase-edge", "EndpointConfig": map[string]any{"Aliases": []any{"provisioning"}}},
		"a fixed IP":    {"Container": "excalibase-edge", "EndpointConfig": map[string]any{"IPAMConfig": map[string]any{"IPv4Address": "10.0.0.2"}}},
		"no container":  {"Container": ""},
		"unknown field": {"Container": "x", "Future": true},
	} {
		if err := policy.CheckNetworkConnect(mustJSON(t, body)); err == nil {
			t.Errorf("%s: connect allowed", name)
		}
	}
}

func TestCheckVolumeCreate(t *testing.T) {
	policy := appsPolicy()
	good := map[string]any{"Name": "excalibase-proj-disk-1", "Driver": "local", "Labels": map[string]any{"excalibase.managed": "true", "excalibase.app": "a1"}}
	if err := policy.CheckVolumeCreate(mustJSON(t, good)); err != nil {
		t.Fatalf("app disk refused: %v", err)
	}
	cases := map[string]map[string]any{
		"platform volume":   {"Name": "excalibase-platform-postgres", "Labels": map[string]any{"excalibase.managed": "true", "excalibase.app": "a1"}},
		"anonymous":         {"Labels": map[string]any{"excalibase.managed": "true", "excalibase.app": "a1"}},
		"no managed label":  {"Name": "excalibase-proj-d"},
		"a driver":          {"Name": "excalibase-proj-d", "Driver": "nfs", "Labels": map[string]any{"excalibase.managed": "true", "excalibase.app": "a1"}},
		"bind via options":  {"Name": "excalibase-proj-d", "DriverOpts": map[string]any{"type": "none", "o": "bind", "device": "/"}, "Labels": map[string]any{"excalibase.managed": "true", "excalibase.app": "a1"}},
		"a cluster volume":  {"Name": "excalibase-proj-d", "ClusterVolumeSpec": map[string]any{"Group": "x"}, "Labels": map[string]any{"excalibase.managed": "true", "excalibase.app": "a1"}},
		"an unknown field":  {"Name": "excalibase-proj-d", "Future": 1, "Labels": map[string]any{"excalibase.managed": "true", "excalibase.app": "a1"}},
		"bare prefix names": {"Name": "excalibase-proj-", "Labels": map[string]any{"excalibase.managed": "true", "excalibase.app": "a1"}},
	}
	for name, body := range cases {
		if err := policy.CheckVolumeCreate(mustJSON(t, body)); err == nil {
			t.Errorf("%s: volume create allowed", name)
		}
	}
}

func TestCheckManagedListFilter(t *testing.T) {
	ok := url.Values{"all": {"1"}, "filters": {`{"label":["excalibase.managed=true","excalibase.app=a1"]}`}}
	if err := checkManagedFilter(ok, "excalibase.managed"); err != nil {
		t.Fatalf("filtered list refused: %v", err)
	}
	for name, query := range map[string]url.Values{
		"no filter":          {"all": {"1"}},
		"other label only":   {"filters": {`{"label":["excalibase.app=a1"]}`}},
		"label set to false": {"filters": {`{"label":["excalibase.managed=false"]}`}},
		"label without =":    {"filters": {`{"label":["excalibase.managed"]}`}},
		"two filter params":  {"filters": {`{"label":["excalibase.managed=true"]}`, `{}`}},
		"not json":           {"filters": {`label=excalibase.managed=true`}},
	} {
		if err := checkManagedFilter(query, "excalibase.managed"); err == nil {
			t.Errorf("%s: list allowed", name)
		}
	}
}

func TestCheckCreateAllowsAnAppContainer(t *testing.T) {
	body := createBody(t, func(b map[string]any) {
		host := hostConfig(b)
		host["PortBindings"] = nil
		host["CapDrop"] = []any{"ALL"}
		host["CapAdd"] = []any{"NET_BIND_SERVICE"}
		host["SecurityOpt"] = []any{"no-new-privileges"}
		host["PidsLimit"] = 1024
		host["Runtime"] = "runsc"
		host["NetworkMode"] = "excalibase-proj-p1"
		host["Mounts"] = []any{map[string]any{"Type": "volume", "Source": "excalibase-proj-disk-1", "Target": "/data"}}
		b["NetworkingConfig"] = map[string]any{"EndpointsConfig": map[string]any{"excalibase-proj-p1": map[string]any{}}}
	})
	if err := appsPolicy().CheckCreate("excalibase-app-1", body); err != nil {
		t.Fatalf("app container refused: %v", err)
	}
	tool := createBody(t, func(b map[string]any) {
		hostConfig(b)["PortBindings"] = nil
		hostConfig(b)["NetworkMode"] = "none"
		b["NetworkingConfig"] = map[string]any{"EndpointsConfig": map[string]any{}}
	})
	if err := appsPolicy().CheckCreate("excalibase-disk-1", tool); err != nil {
		t.Fatalf("tool container without a network refused: %v", err)
	}
	other := createBody(t, func(b map[string]any) { hostConfig(b)["CapAdd"] = []any{"NET_BIND_SERVICE", "NET_ADMIN"} })
	if err := appsPolicy().CheckCreate("excalibase-app-2", other); err == nil {
		t.Fatal("NET_ADMIN beside NET_BIND_SERVICE allowed")
	}
}

// An unsandboxed app may add back what it needs to step down from root, and nothing more.
func TestCheckCreateAdmitsOnlyTheStepDownCapabilities(t *testing.T) {
	stepDown := []any{"CHOWN", "DAC_OVERRIDE", "FOWNER", "SETUID", "SETGID", "NET_BIND_SERVICE", "cap_setuid"}
	body := createBody(t, func(b map[string]any) { hostConfig(b)["CapAdd"] = stepDown })
	if err := appsPolicy().CheckCreate("excalibase-app-1", body); err != nil {
		t.Fatalf("step-down capabilities refused: %v", err)
	}
	for _, capability := range []string{"NET_RAW", "SYS_ADMIN", "SYS_PTRACE", "SETPCAP", "SETFCAP", "MKNOD", "KILL", "SYS_CHROOT", "FSETID", "AUDIT_WRITE", "DAC_READ_SEARCH", "ALL"} {
		body := createBody(t, func(b map[string]any) { hostConfig(b)["CapAdd"] = []any{"SETUID", capability} })
		if err := appsPolicy().CheckCreate("excalibase-app-1", body); err == nil {
			t.Errorf("CapAdd %s allowed", capability)
		}
	}
}

func appsProxyEngine(t *testing.T) (*fakeEngine, string) {
	t.Helper()
	engine, proxy := newProxyWith(t, appsPolicy())
	engine.containers["excalibase-edge"] = map[string]string{"com.docker.compose.service": "edge"}
	return engine, proxy.URL
}

func TestHandlerForwardsTheAppCalls(t *testing.T) {
	engine, proxy := appsProxyEngine(t)
	engine.volumes = map[string]map[string]string{"excalibase-proj-disk": {"excalibase.managed": "true", "excalibase.app": "a1"}}
	list := "/v1.47/containers/json?all=1&filters=" + url.QueryEscape(`{"label":["excalibase.managed=true"]}`)
	volumes := "/v1.47/volumes?filters=" + url.QueryEscape(`{"label":["excalibase.managed=true"]}`)
	allowed := []struct{ method, path, body string }{
		{http.MethodGet, "/v1.47/info", ""},
		{http.MethodGet, list, ""},
		{http.MethodGet, "/v1.47/containers/excalibase-p1-postgres/logs?stdout=1&stderr=1&timestamps=1&tail=100", ""},
		{http.MethodPost, "/v1.47/containers/excalibase-p1-postgres/wait", ""},
		{http.MethodPost, "/v1.47/networks/create", string(networkCreateBody(t, nil))},
		{http.MethodGet, "/v1.47/networks/excalibase-proj-p1", ""},
		{http.MethodDelete, "/v1.47/networks/excalibase-proj-p1", ""},
		{http.MethodPost, "/v1.47/networks/excalibase-proj-p1/connect", `{"Container":"excalibase-edge"}`},
		{http.MethodPost, "/v1.47/networks/excalibase-proj-p1/connect", `{"Container":"excalibase-p1-postgres"}`},
		{http.MethodPost, "/v1.47/networks/excalibase-proj-p1/disconnect", `{"Container":"excalibase-edge","Force":true}`},
		{http.MethodPost, "/v1.47/volumes/create", `{"Name":"excalibase-proj-disk","Labels":{"excalibase.managed":"true","excalibase.app":"a1"}}`},
		{http.MethodGet, "/v1.47/volumes/excalibase-proj-disk", ""},
		{http.MethodDelete, "/v1.47/volumes/excalibase-proj-disk", ""},
		{http.MethodGet, volumes, ""},
	}
	for _, tc := range allowed {
		if resp := call(t, proxy, tc.method, tc.path, tc.body); resp.StatusCode != http.StatusOK {
			t.Errorf("%s %s = %d, want forwarded", tc.method, tc.path, resp.StatusCode)
		}
	}
	if !engine.reached("POST /v1.47/networks/excalibase-proj-p1/connect") {
		t.Fatal("connect never reached the engine")
	}
}

func TestHandlerRefusesAppCallsOutsideTheScope(t *testing.T) {
	engine, proxy := appsProxyEngine(t)
	refused := []struct{ method, path, body string }{
		{http.MethodGet, "/v1.47/containers/json?all=1", ""},
		{http.MethodGet, "/v1.47/containers/excalibase-provisioning/logs?stdout=1", ""},
		{http.MethodPost, "/v1.47/containers/excalibase-provisioning/wait", ""},
		{http.MethodGet, "/v1.47/containers/excalibase-edge/logs", ""},
		{http.MethodPost, "/v1.47/containers/excalibase-edge/stop", ""},
		{http.MethodPost, "/v1.47/networks/create", string(networkCreateBody(t, func(b map[string]any) { b["Name"] = "excalibase-platform" }))},
		{http.MethodGet, "/v1.47/networks/excalibase-platform", ""},
		{http.MethodGet, "/v1.47/networks", ""},
		{http.MethodDelete, "/v1.47/networks/excalibase-tenants", ""},
		{http.MethodPost, "/v1.47/networks/excalibase-platform/connect", `{"Container":"excalibase-p1-postgres"}`},
		{http.MethodPost, "/v1.47/networks/excalibase-proj-p1/connect", `{"Container":"excalibase-provisioning"}`},
		{http.MethodPost, "/v1.47/networks/excalibase-proj-p1/connect", `{"Container":"excalibase-edge","EndpointConfig":{"Aliases":["studio"]}}`},
		{http.MethodPost, "/v1.47/networks/excalibase-proj-p1/disconnect", `{"Container":"excalibase-provisioning"}`},
		{http.MethodPost, "/v1.47/networks/excalibase-proj-p1/disconnect", `{"Container":"excalibase-edge","EndpointConfig":{"Aliases":["studio"]}}`},
		{http.MethodPost, "/v1.47/networks/prune", ""},
		{http.MethodPost, "/v1.47/volumes/create", `{"Name":"excalibase-platform-postgres","Labels":{"excalibase.managed":"true"}}`},
		{http.MethodGet, "/v1.47/volumes/excalibase-platform-secrets", ""},
		{http.MethodDelete, "/v1.47/volumes/excalibase-platform-postgres", ""},
		{http.MethodGet, "/v1.47/volumes", ""},
		{http.MethodPost, "/v1.47/volumes/prune", ""},
		{http.MethodPost, "/v1.47/containers/excalibase-p1-postgres/update", `{"Memory":0}`},
	}
	for _, tc := range refused {
		resp := call(t, proxy, tc.method, tc.path, tc.body)
		if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s %s = %d, want refused", tc.method, tc.path, resp.StatusCode)
		}
	}
	for _, mutating := range []string{"POST /v1.47/networks/excalibase-proj-p1/disconnect", "DELETE /v1.47/volumes/excalibase-platform-postgres",
		"DELETE /v1.47/networks/excalibase-tenants", "POST /v1.47/containers/excalibase-edge/stop"} {
		if engine.reached(mutating) {
			t.Errorf("%s reached the engine", mutating)
		}
	}
}

// EXC-608: through the proxy the edge joins a project network under the listed platform names, and a
// managed container never takes a name, listed or not.
func TestHandlerLetsTheEdgeAloneJoinUnderThePlatformsNames(t *testing.T) {
	policy := appsPolicy()
	policy.EdgeAliases = []string{"api.localhost", "studio.localhost"}
	engine, proxy := newProxyWith(t, policy)
	engine.containers["excalibase-edge"] = map[string]string{"com.docker.compose.service": "edge"}
	path := "/v1.47/networks/excalibase-proj-p1/connect"
	if resp := call(t, proxy.URL, http.MethodPost, path, `{"Container":"excalibase-edge","EndpointConfig":{"Aliases":["api.localhost","studio.localhost"]}}`); resp.StatusCode != http.StatusOK {
		t.Fatalf("the edge under the platform's names = %d, want forwarded", resp.StatusCode)
	}
	for _, body := range []string{
		`{"Container":"excalibase-p1-postgres","EndpointConfig":{"Aliases":["api.localhost"]}}`,
		`{"Container":"excalibase-edge","EndpointConfig":{"Aliases":["excalibase-p1-postgres"]}}`,
	} {
		if resp := call(t, proxy.URL, http.MethodPost, path, body); resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s = %d, want refused", body, resp.StatusCode)
		}
	}
}

// Without an edge container named, nothing outside the managed set is ever connected.
func TestHandlerConnectsNoUnmanagedContainerWithoutAnEdge(t *testing.T) {
	engine, proxy := newProxyWith(t, testPolicy())
	engine.containers["excalibase-edge"] = map[string]string{}
	resp := call(t, proxy.URL, http.MethodPost, "/v1.47/networks/excalibase-proj-p1/connect", `{"Container":"excalibase-edge"}`)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("connect of an unmanaged container = %d, want 403", resp.StatusCode)
	}
}

// EXC-965: provisioning calls each project's function runtime, so it alone may join the runtime's
// own network, and no other network.
func TestHandlerLetsTheFunctionCallerJoinOnlyFunctionRuntimeNetworks(t *testing.T) {
	policy := appsPolicy()
	policy.FunctionCaller = "excalibase-provisioning"
	engine, proxy := newProxyWith(t, policy)
	engine.containers["excalibase-provisioning"] = map[string]string{}
	engine.containers["excalibase-postgres"] = map[string]string{}
	fnName := policy.NetworkPrefix + "fn-0123456789ab"
	fnNetwork := "/v1.47/networks/" + fnName
	engine.netLabels = map[string]map[string]string{fnName: functionNetworkLabels(policy)}
	for _, action := range []string{"/connect", "/disconnect"} {
		if resp := call(t, proxy.URL, http.MethodPost, fnNetwork+action, `{"Container":"excalibase-provisioning"}`); resp.StatusCode != http.StatusOK {
			t.Errorf("provisioning on a function network%s = %d, want forwarded", action, resp.StatusCode)
		}
	}
	for name, tc := range map[string]struct{ path, body string }{
		"a project network": {"/v1.47/networks/" + policy.NetworkPrefix + "p1/connect", `{"Container":"excalibase-provisioning"}`},
		"with an alias":     {fnNetwork + "/connect", `{"Container":"excalibase-provisioning","EndpointConfig":{"Aliases":["api.localhost"]}}`},
		"another unmanaged": {fnNetwork + "/connect", `{"Container":"excalibase-postgres"}`},
		"the prefix itself": {"/v1.47/networks/" + policy.NetworkPrefix + "fn/connect", `{"Container":"excalibase-provisioning"}`},
		"fn- with no id":    {"/v1.47/networks/" + policy.NetworkPrefix + "fn-/connect", `{"Container":"excalibase-provisioning"}`},
		"lookalike prefix":  {"/v1.47/networks/" + policy.NetworkPrefix + "fnx-1/connect", `{"Container":"excalibase-provisioning"}`},
	} {
		if resp := call(t, proxy.URL, http.MethodPost, tc.path, tc.body); resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s = %d, want refused", name, resp.StatusCode)
		}
	}
}

func functionNetworkLabels(policy Policy) map[string]string {
	return map[string]string{policy.ManagedLabel: "true", componentLabel: ComponentFunctionRuntime}
}

// EXC-965: the name alone does not make a network the runtime's. A network that carries the name
// but not the component label (a project network made to look like one, or one an app made) is refused.
func TestHandlerRefusesTheFunctionCallerOnAFunctionNamedNetworkWithoutTheLabel(t *testing.T) {
	policy := appsPolicy()
	policy.FunctionCaller = "excalibase-provisioning"
	fnName := policy.NetworkPrefix + "fn-0123456789ab"
	for name, labels := range map[string]map[string]string{
		"no labels":             {},
		"managed only":          {policy.ManagedLabel: "true"},
		"another component":     {policy.ManagedLabel: "true", componentLabel: componentApp},
		"component not managed": {componentLabel: ComponentFunctionRuntime},
	} {
		for _, action := range []string{"/connect", "/disconnect"} {
			engine, proxy := newProxyWith(t, policy)
			engine.containers["excalibase-provisioning"] = map[string]string{}
			engine.netLabels = map[string]map[string]string{fnName: labels}
			resp := call(t, proxy.URL, http.MethodPost, "/v1.47/networks/"+fnName+action, `{"Container":"excalibase-provisioning"}`)
			if resp.StatusCode != http.StatusForbidden {
				t.Errorf("%s%s = %d, want refused", name, action, resp.StatusCode)
			}
		}
	}
}

// A network the engine cannot read is not admitted; one that is gone is refused on a join and
// forwarded on a leave, where the engine's own answer is the useful one.
func TestHandlerFailsClosedWhenTheFunctionNetworkCannotBeRead(t *testing.T) {
	policy := appsPolicy()
	policy.FunctionCaller = "excalibase-provisioning"
	fnName := policy.NetworkPrefix + "fn-0123456789ab"
	path := "/v1.47/networks/" + fnName
	engine, proxy := newProxyWith(t, policy)
	engine.containers["excalibase-provisioning"] = map[string]string{}
	engine.netLabels = map[string]map[string]string{fnName: functionNetworkLabels(policy)}
	engine.brokenNets = map[string]bool{fnName: true}
	for _, action := range []string{"/connect", "/disconnect"} {
		if resp := call(t, proxy.URL, http.MethodPost, path+action, `{"Container":"excalibase-provisioning"}`); resp.StatusCode != http.StatusBadGateway {
			t.Errorf("unreadable network%s = %d, want 502", action, resp.StatusCode)
		}
	}
	engine.netLabels = map[string]map[string]string{}
	engine.brokenNets = nil
	if resp := call(t, proxy.URL, http.MethodPost, path+"/connect", `{"Container":"excalibase-provisioning"}`); resp.StatusCode != http.StatusForbidden {
		t.Errorf("join of a missing network = %d, want refused", resp.StatusCode)
	}
	if resp := call(t, proxy.URL, http.MethodPost, path+"/disconnect", `{"Container":"excalibase-provisioning"}`); resp.StatusCode != http.StatusOK {
		t.Errorf("leave of a missing network = %d, want forwarded", resp.StatusCode)
	}
}

func TestHandlerNamesNoFunctionCallerByDefault(t *testing.T) {
	engine, proxy := newProxyWith(t, appsPolicy())
	engine.containers["excalibase-provisioning"] = map[string]string{}
	resp := call(t, proxy.URL, http.MethodPost, "/v1.47/networks/excalibase-proj-fn-0123456789ab/connect", `{"Container":"excalibase-provisioning"}`)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("with no function caller named = %d, want refused", resp.StatusCode)
	}
}

// EXC-660: a project's previews share a network named after the prefix and the pv- segment, labelled with the project and
// as a preview; it is made like any project network and the proxy has no separate rule for it.
func TestCheckNetworkCreateAllowsAPreviewNetwork(t *testing.T) {
	policy := appsPolicy()
	body := networkCreateBody(t, func(b map[string]any) {
		b["Name"] = policy.NetworkPrefix + "pv-proj-abc"
		b["Labels"] = map[string]any{"excalibase.managed": "true", "excalibase.project": "proj-abc", "excalibase.preview": "true"}
	})
	if err := policy.CheckNetworkCreate(body); err != nil {
		t.Fatalf("a preview network was refused: %v", err)
	}
}
