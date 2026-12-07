package engineproxy

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// EXC-965: a function runtime's network has its own bridge under the project wildcard, so the host
// firewall can hold it to the TCP ports of its allowlist; the proxy writes those ports down for it.

const functionNet = "excalibase-proj-fn-0123456789ab"

func TestAFunctionBridgeIsUnderTheProjectWildcardAndNoProjectBridgeIsUnderItsOwn(t *testing.T) {
	name := FunctionBridgeName(functionNet, "443")
	if !strings.HasPrefix(name, ProjectBridgePrefix) || !strings.HasPrefix(name, FunctionBridgePrefix) || len(name) > 15 || !interfaceName.MatchString(name) {
		t.Fatalf("function bridge %q", name)
	}
	if name == FunctionBridgeName("excalibase-proj-fn-ba9876543210", "443") {
		t.Fatal("two function networks share a bridge")
	}
	// A changed allowlist is a new bridge, which starts with no line in the firewall: closed, never the old ports.
	if name == FunctionBridgeName(functionNet, "443,8443") || name == FunctionBridgeName(functionNet, "") {
		t.Fatal("a network keeps its bridge across a change of ports")
	}
	if name != FunctionBridgeName(functionNet, "443") {
		t.Fatal("the same network and ports name two bridges")
	}
	for _, network := range []string{"excalibase-proj-p1", "excalibase-proj-p2", functionNet} {
		if strings.HasPrefix(ProjectBridgeName(network), FunctionBridgePrefix) {
			t.Fatalf("project bridge %q falls under the function wildcard", ProjectBridgeName(network))
		}
	}
}

func functionNetworkBody(t *testing.T, name string, internal bool, options, labels map[string]string) []byte {
	t.Helper()
	all := map[string]string{ManagedLabel: "true"}
	if strings.Contains(name, "-"+FunctionNetworkPrefix) {
		all[componentLabel] = ComponentFunctionRuntime
	}
	for key, value := range labels {
		all[key] = value
	}
	body, err := json.Marshal(map[string]any{"Name": name, "Driver": "bridge", "Internal": internal, "Options": options, "Labels": all})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestAFunctionNetworkWithARouteMustNameItsFunctionBridge(t *testing.T) {
	ports := map[string]string{FunctionEgressPortsLabel: "443"}
	cases := []struct {
		label    string
		network  string
		options  map[string]string
		labels   map[string]string
		admitted bool
	}{
		{"its function bridge", functionNet, map[string]string{bridgeNameOption: FunctionBridgeName(functionNet, "443")}, ports, true},
		{"the bridge of other ports", functionNet, map[string]string{bridgeNameOption: FunctionBridgeName(functionNet, "8443")}, ports, false},
		{"a project bridge", functionNet, map[string]string{bridgeNameOption: ProjectBridgeName(functionNet)}, ports, false},
		{"no bridge name", functionNet, nil, ports, false},
		{"a project network naming a function bridge", "excalibase-proj-p1", map[string]string{bridgeNameOption: FunctionBridgeName("excalibase-proj-p1", "")}, nil, false},
		{"ports on a project network", "excalibase-proj-p1", map[string]string{bridgeNameOption: ProjectBridgeName("excalibase-proj-p1")}, ports, false},
		{"ports that are not ports", functionNet, map[string]string{bridgeNameOption: FunctionBridgeName(functionNet, "443 -j ACCEPT")}, map[string]string{FunctionEgressPortsLabel: "443 -j ACCEPT"}, false},
	}
	for _, c := range cases {
		t.Run(c.label, func(t *testing.T) {
			err := fencedPolicy().CheckNetworkCreate(functionNetworkBody(t, c.network, false, c.options, c.labels))
			if (err == nil) != c.admitted {
				t.Fatalf("admitted=%v, want %v: %v", err == nil, c.admitted, err)
			}
		})
	}
}

func TestEgressPortsAreReadStrictly(t *testing.T) {
	good := map[string]string{"443": "443", "80,443,8443": "80,443,8443", "1,65535": "1,65535"}
	for raw, want := range good {
		ports, err := ParseEgressPorts(raw)
		if err != nil || FormatEgressPorts(ports) != want {
			t.Errorf("%q: %v %v", raw, ports, err)
		}
	}
	for _, raw := range []string{"", "0", "65536", "443,80", "443,443", "443,", "+443", "0443", "443 ", "https", "1-100"} {
		if ports, err := ParseEgressPorts(raw); err == nil {
			t.Errorf("%q read as %v", raw, ports)
		}
	}
	many := make([]string, maxEgressPorts+1)
	for i := range many {
		many[i] = FormatEgressPorts([]int{1000 + i})
	}
	if _, err := ParseEgressPorts(strings.Join(many, ",")); err == nil {
		t.Error("more ports than an allowlist can hold were read")
	}
}

func networksEngine(t *testing.T, listed any) *Handler {
	t.Helper()
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || stripVersion(r.URL.Path) != "/networks" || listed == nil {
			http.Error(w, `{"message":"engine down"}`, http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(listed)
	}))
	t.Cleanup(engine.Close)
	target, _ := url.Parse(engine.URL)
	policy := fencedPolicy()
	return NewHandler(policy, target, http.DefaultTransport)
}

func fnNetworkJSON(name, bridge, ports string, function bool) map[string]any {
	labels := map[string]string{ManagedLabel: "true"}
	if function {
		labels[componentLabel] = ComponentFunctionRuntime
	}
	if ports != "" {
		labels[FunctionEgressPortsLabel] = ports
	}
	options := map[string]string{}
	if bridge != "" {
		options[bridgeNameOption] = bridge
	}
	return map[string]any{"Name": name, "Driver": "bridge", "Options": options, "Labels": labels}
}

func TestResolveFunctionPortsNamesEachFunctionBridgeAndItsPorts(t *testing.T) {
	other := "excalibase-proj-fn-ba9876543210"
	handler := networksEngine(t, []any{
		fnNetworkJSON(functionNet, FunctionBridgeName(functionNet, "443,8443"), "443,8443", true),
		fnNetworkJSON(other, FunctionBridgeName(other, "80"), "80", true),
		// The bridge of other ports: the label changed under it, so no line, and it stays closed.
		fnNetworkJSON("excalibase-proj-fn-444444444444", FunctionBridgeName("excalibase-proj-fn-444444444444", "443"), "80", true),
		// No ports: an internal runtime, nothing to let through.
		fnNetworkJSON("excalibase-proj-fn-111111111111", FunctionBridgeName("excalibase-proj-fn-111111111111", ""), "", true),
		// A bridge off the function wildcard is not one the firewall can hold to ports: no line, so it stays closed.
		fnNetworkJSON("excalibase-proj-fn-222222222222", ProjectBridgeName("excalibase-proj-fn-222222222222"), "443", true),
		// Not a function network, whatever its labels say.
		fnNetworkJSON("excalibase-proj-p1", ProjectBridgeName("excalibase-proj-p1"), "443", false),
		fnNetworkJSON("someone-elses-fn-333333333333", FunctionBridgeName("someone-elses-fn-333333333333", "443"), "443", true),
	})
	lines, err := handler.ResolveFunctionPorts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{FunctionBridgeName(functionNet, "443,8443") + " 443,8443", FunctionBridgeName(other, "80") + " 80"}
	if FunctionBridgeName(other, "80") < FunctionBridgeName(functionNet, "443,8443") {
		want[0], want[1] = want[1], want[0]
	}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Fatalf("lines:\n%s\nwant:\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
}

// What cannot be read is never guessed at: a bad label is an error and gives no line, and an engine
// that does not answer gives none at all.
func TestResolveFunctionPortsGuessesNothing(t *testing.T) {
	handler := networksEngine(t, []any{fnNetworkJSON(functionNet, FunctionBridgeName(functionNet, "443 -j ACCEPT"), "443 -j ACCEPT", true)})
	if lines, err := handler.ResolveFunctionPorts(context.Background()); err == nil || len(lines) != 0 {
		t.Fatalf("a bad label resolved %v (err %v)", lines, err)
	}
	if lines, err := networksEngine(t, nil).ResolveFunctionPorts(context.Background()); err == nil || len(lines) != 0 {
		t.Fatalf("an engine down resolved %v (err %v)", lines, err)
	}
}

// A function runtime starts only on its own function bridge: one left on a project bridge by an older
// release would be held to no port, so it waits for provisioning to remake its network.
func TestAFunctionRuntimeStartsOnlyOnItsFunctionBridge(t *testing.T) {
	runtime := &restartContainer{labels: map[string]string{ManagedLabel: "true", componentLabel: ComponentFunctionRuntime},
		mode: functionNet, policy: "no", status: "created"}
	engine, handler, _ := restartProxy(t, map[string]*restartContainer{"fn": runtime, testFirewall: firewall("running", "healthy")})
	engine.networks = map[string]map[string]any{functionNet: {"Driver": "bridge", "Internal": false,
		"Labels":  map[string]string{FunctionEgressPortsLabel: "443"},
		"Options": map[string]string{bridgeNameOption: ProjectBridgeName(functionNet)}}}
	if resp := serve(t, handler, http.MethodPost, "/containers/fn/start", ""); resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("start answered %d on a project bridge", resp.StatusCode)
	}
	engine.networks[functionNet]["Options"] = map[string]string{bridgeNameOption: FunctionBridgeName(functionNet, "80")}
	if resp := serve(t, handler, http.MethodPost, "/containers/fn/start", ""); resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("start answered %d on the bridge of other ports", resp.StatusCode)
	}
	engine.networks[functionNet]["Options"] = map[string]string{bridgeNameOption: FunctionBridgeName(functionNet, "443")}
	if resp := serve(t, handler, http.MethodPost, "/containers/fn/start", ""); resp.StatusCode/100 != 2 {
		t.Fatalf("start answered %d on its function bridge", resp.StatusCode)
	}
}
