package main

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/engineproxy"
)

func env(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

func TestLoadConfigReadsThePolicyFromTheEnvironment(t *testing.T) {
	cfg, err := loadConfig(env(map[string]string{
		"ENGINE_SOCKET":        "/run/podman/podman.sock",
		"PROXY_NETWORKS":       "excalibase-tenants, excalibase-x",
		"PROXY_NETWORK_PREFIX": "excalibase-proj-",
		"PROXY_PORT_BIND_IPS":  "127.0.0.1,0.0.0.0",
		"PROXY_RUNTIMES":       "runsc",
		"PROXY_VOLUME_PREFIX":  "excalibase-proj-",
		"PROXY_EDGE_CONTAINER": "excalibase-edge",
		"PROXY_EDGE_ALIASES":   "studio.localhost, api.localhost",
	}))
	if err != nil {
		t.Fatal(err)
	}
	want := engineproxy.Policy{
		ManagedLabel:    engineproxy.ManagedLabel,
		Networks:        []string{"excalibase-tenants", "excalibase-x"},
		NetworkPrefix:   "excalibase-proj-",
		PortBindIPs:     []string{"127.0.0.1", "0.0.0.0"},
		Runtimes:        []string{"runsc"},
		VolumePrefix:    "excalibase-proj-",
		ContainerPrefix: "excalibase-",
		EdgeContainer:   "excalibase-edge",
		EdgeAliases:     []string{"studio.localhost", "api.localhost"},
		// No ENGINE_SOCKET_UID: Docker, with volumes and no root.
		RequireAppDiskRoot: true,
	}
	if !reflect.DeepEqual(cfg.policy, want) {
		t.Fatalf("policy = %+v\nwant %+v", cfg.policy, want)
	}
	if cfg.socket != "/run/podman/podman.sock" || cfg.listen != ":2375" {
		t.Fatalf("socket %q listen %q", cfg.socket, cfg.listen)
	}
}

func TestLoadConfigDefaultsToLoopbackPortsAndTheDockerSocket(t *testing.T) {
	cfg, err := loadConfig(env(map[string]string{"PROXY_NETWORKS": "excalibase-tenants"}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.socket != "/var/run/docker.sock" || !reflect.DeepEqual(cfg.policy.PortBindIPs, []string{"127.0.0.1"}) {
		t.Fatalf("defaults: socket %q ports %v", cfg.socket, cfg.policy.PortBindIPs)
	}
	if len(cfg.policy.Runtimes) != 0 || cfg.policy.NetworkPrefix != "" {
		t.Fatalf("runtimes %v prefix %q, want none", cfg.policy.Runtimes, cfg.policy.NetworkPrefix)
	}
}

func TestLoadConfigRefusesNoNetworks(t *testing.T) {
	if _, err := loadConfig(env(nil)); err == nil || !strings.Contains(err.Error(), "PROXY_NETWORKS") {
		t.Fatalf("err = %v, want PROXY_NETWORKS required", err)
	}
}

func TestLoadConfigRefusesAPrefixThatAdmitsEverything(t *testing.T) {
	for _, key := range []string{"PROXY_NETWORK_PREFIX", "PROXY_VOLUME_PREFIX"} {
		for _, prefix := range []string{"e", "excalibase-", "excalibase", "excalibase-platform"} {
			_, err := loadConfig(env(map[string]string{"PROXY_NETWORKS": "x", key: prefix}))
			if err == nil {
				t.Errorf("%s %q accepted", key, prefix)
			}
		}
	}
}

func TestLoadConfigRefusesAnEdgeContainerThatIsNotAName(t *testing.T) {
	for _, edge := range []string{"../edge", "edge/x", "-edge", "edge x"} {
		_, err := loadConfig(env(map[string]string{"PROXY_NETWORKS": "excalibase-tenants", "PROXY_EDGE_CONTAINER": edge}))
		if err == nil || !strings.Contains(err.Error(), "PROXY_EDGE_CONTAINER") {
			t.Errorf("edge %q: err = %v, want refused", edge, err)
		}
	}
}

func TestLoadConfigReadsTheImagesThatMayJoinANetworkNamespace(t *testing.T) {
	image := "ghcr.io/documentdb/documentdb-kubernetes-operator/gateway@sha256:" + strings.Repeat("ab", 32)
	cfg, err := loadConfig(env(map[string]string{"PROXY_NETWORKS": "excalibase-tenants", "PROXY_NETNS_JOIN_IMAGES": " " + image + " "}))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg.policy.NetnsJoinImages, []string{image}) {
		t.Fatalf("images = %v", cfg.policy.NetnsJoinImages)
	}
}

func TestLoadConfigReadsANetnsJoinImageWrittenAsTagAndDigest(t *testing.T) {
	image := "excalibase/documentdb-gateway:0.117.0@sha256:" + strings.Repeat("ab", 32)
	cfg, err := loadConfig(env(map[string]string{"PROXY_NETWORKS": "excalibase-tenants", "PROXY_NETNS_JOIN_IMAGES": image}))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg.policy.NetnsJoinImages, []string{image}) {
		t.Fatalf("images = %v", cfg.policy.NetnsJoinImages)
	}
}

func TestLoadConfigRefusesANetnsJoinImageNotPinnedByDigest(t *testing.T) {
	for _, image := range []string{
		"ghcr.io/documentdb/documentdb-kubernetes-operator/gateway:0.117.0",
		"ghcr.io/documentdb/documentdb-kubernetes-operator/gateway",
		"ghcr.io/documentdb/gateway@sha256:abc",
		"gateway@sha256:" + strings.Repeat("ab", 32),
		"ghcr.io/documentdb/gateway@sha256:" + strings.Repeat("a", 63),
		"ghcr.io/documentdb/gateway@sha256:" + strings.Repeat("a", 65),
		"ghcr.io/documentdb/gateway@sha512:" + strings.Repeat("a", 128),
		"ghcr.io/documentdb/gateway@sha256:" + strings.Repeat("a", 64) + "@sha256:" + strings.Repeat("a", 64),
		"excalibase/documentdb-gateway:-bad@sha256:" + strings.Repeat("a", 64),
		"excalibase/documentdb-gateway:" + strings.Repeat("a", 129) + "@sha256:" + strings.Repeat("a", 64),
	} {
		_, err := loadConfig(env(map[string]string{"PROXY_NETWORKS": "excalibase-tenants", "PROXY_NETNS_JOIN_IMAGES": image}))
		if err == nil || !strings.Contains(err.Error(), "PROXY_NETNS_JOIN_IMAGES") {
			t.Errorf("%s: err = %v, want refused", image, err)
		}
	}
}

// EXC-592: the tenant host-port range, the same one provisioning allocates from.
func TestLoadConfigReadsTheTenantHostPortRange(t *testing.T) {
	cfg, err := loadConfig(env(map[string]string{"PROXY_NETWORKS": "excalibase-tenants", "PROXY_HOST_PORTS": " 30000 - 30999 "}))
	if err != nil || cfg.policy.HostPorts != (engineproxy.HostPortRange{Low: 30000, High: 30999}) {
		t.Fatalf("range %+v err %v", cfg.policy.HostPorts, err)
	}
	for _, raw := range []string{"30000", "a-b", "30999-30000", "80-1000", "30000-70000"} {
		if _, err := loadConfig(env(map[string]string{"PROXY_NETWORKS": "excalibase-tenants", "PROXY_HOST_PORTS": raw})); err == nil {
			t.Errorf("%q accepted", raw)
		}
	}
	cfg, _ = loadConfig(env(map[string]string{"PROXY_NETWORKS": "excalibase-tenants"}))
	if cfg.policy.HostPorts != (engineproxy.HostPortRange{}) {
		t.Fatalf("unset admits %+v", cfg.policy.HostPorts)
	}
}

func TestLoadConfigRefusesEdgeAliasesThatAreNotHostnamesOrHaveNoEdge(t *testing.T) {
	for name, values := range map[string]map[string]string{
		"not a hostname": {"PROXY_NETWORKS": "n", "PROXY_EDGE_CONTAINER": "excalibase-edge", "PROXY_EDGE_ALIASES": "api.localhost,bad name"},
		"no edge":        {"PROXY_NETWORKS": "n", "PROXY_EDGE_ALIASES": "api.localhost"},
	} {
		if _, err := loadConfig(env(values)); err == nil || !strings.Contains(err.Error(), "PROXY_EDGE_ALIASES") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

const watcherImage = "docker.io/excalibase/excalibase-watcher-go@sha256:7b2f9feb21b2a92b34c3f7b136399c619d460bf5d296215b8662a7a334126d9e"

func TestLoadConfigReadsTheBusNetworkAndItsWatcherImage(t *testing.T) {
	cfg, err := loadConfig(env(map[string]string{
		"PROXY_NETWORKS": "excalibase-tenants", "PROXY_CDC_NETWORK": "excalibase-cdc", "PROXY_CDC_IMAGES": watcherImage,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.policy.CDCNetwork != "excalibase-cdc" || !reflect.DeepEqual(cfg.policy.CDCImages, []string{watcherImage}) {
		t.Fatalf("bus network %q images %v", cfg.policy.CDCNetwork, cfg.policy.CDCImages)
	}
}

func TestLoadConfigRefusesALooseBusNetwork(t *testing.T) {
	cases := map[string]map[string]string{
		"no watcher image":       {"PROXY_CDC_NETWORK": "excalibase-cdc"},
		"image without network":  {"PROXY_CDC_IMAGES": watcherImage},
		"image by tag":           {"PROXY_CDC_NETWORK": "excalibase-cdc", "PROXY_CDC_IMAGES": "docker.io/excalibase/excalibase-watcher-go:1.5.1"},
		"a network anyone joins": {"PROXY_CDC_NETWORK": "excalibase-tenants", "PROXY_CDC_IMAGES": watcherImage},
		"a project network":      {"PROXY_CDC_NETWORK": "excalibase-net-cdc", "PROXY_NETWORK_PREFIX": "excalibase-net-", "PROXY_CDC_IMAGES": watcherImage},
	}
	for name, values := range cases {
		t.Run(name, func(t *testing.T) {
			values["PROXY_NETWORKS"] = "excalibase-tenants"
			if _, err := loadConfig(env(values)); err == nil || !strings.Contains(err.Error(), "PROXY_CDC") {
				t.Fatalf("want a refusal naming PROXY_CDC_*, got %v", err)
			}
		})
	}
}

func TestLoadConfigReadsTheMonitoredPlatformContainers(t *testing.T) {
	cfg, err := loadConfig(env(map[string]string{"PROXY_NETWORKS": "excalibase-tenants", "PROXY_STATS_CONTAINERS": "excalibase-postgres, excalibase-edge"}))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg.policy.StatsContainers, []string{"excalibase-postgres", "excalibase-edge"}) {
		t.Fatalf("stats containers = %v", cfg.policy.StatsContainers)
	}
}

func TestLoadConfigRefusesAMonitoredContainerThatIsNotAName(t *testing.T) {
	for _, name := range []string{"../x", "x/y", "-x", "a b"} {
		if _, err := loadConfig(env(map[string]string{"PROXY_NETWORKS": "excalibase-tenants", "PROXY_STATS_CONTAINERS": name})); err == nil {
			t.Errorf("PROXY_STATS_CONTAINERS %q accepted", name)
		}
	}
}

// EXC-683: the proxy writes down the platform networks' bridges for the host firewall.
func TestLoadConfigReadsTheBridgesTheFirewallNeeds(t *testing.T) {
	cfg, err := loadConfig(env(map[string]string{"PROXY_NETWORKS": "excalibase-tenants",
		"PROXY_BRIDGE_NETWORKS": "excalibase-tenants, excalibase-platform", "PROXY_BRIDGES_FILE": "/var/lib/excalibase-bridges/networks"}))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg.bridgeNetworks, []string{"excalibase-tenants", "excalibase-platform"}) || cfg.bridgesFile != "/var/lib/excalibase-bridges/networks" {
		t.Fatalf("bridges %v file %q", cfg.bridgeNetworks, cfg.bridgesFile)
	}
}

func TestLoadConfigRefusesHalfABridgesSetting(t *testing.T) {
	for _, settings := range []map[string]string{
		{"PROXY_BRIDGE_NETWORKS": "excalibase-tenants"},
		{"PROXY_BRIDGES_FILE": "/var/lib/excalibase-bridges/networks"},
		{"PROXY_BRIDGE_NETWORKS": "excalibase tenants", "PROXY_BRIDGES_FILE": "/var/lib/excalibase-bridges/networks"},
		{"PROXY_BRIDGE_NETWORKS": "excalibase-tenants", "PROXY_BRIDGES_FILE": "relative/networks"},
	} {
		settings["PROXY_NETWORKS"] = "excalibase-tenants"
		if _, err := loadConfig(env(settings)); err == nil {
			t.Errorf("%v accepted", settings)
		}
	}
}

func TestLoadConfigReadsTheRestartGuard(t *testing.T) {
	settings := map[string]string{"PROXY_NETWORKS": "excalibase-tenants", "PROXY_FIREWALL_CONTAINER": "excalibase-host-firewall",
		"PROXY_STOPPED_FILE": "/var/lib/excalibase-bridges/stopped"}
	cfg, err := loadConfig(env(settings))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.restarts == nil || cfg.restarts.FirewallContainer != "excalibase-host-firewall" || cfg.restarts.StoppedFile != "/var/lib/excalibase-bridges/stopped" {
		t.Fatalf("restarts %+v", cfg.restarts)
	}
	// Rootless Podman's bridges live in the user's namespace: nothing to wait for, as the firewall itself decides.
	settings["ENGINE_SOCKET_UID"] = "0"
	if cfg, err = loadConfig(env(settings)); err != nil || cfg.restarts != nil {
		t.Fatalf("rootless Podman: restarts %+v, err %v", cfg.restarts, err)
	}
}

func TestLoadConfigRefusesHalfARestartGuard(t *testing.T) {
	for _, settings := range []map[string]string{
		{"PROXY_FIREWALL_CONTAINER": "excalibase-host-firewall"},
		{"PROXY_STOPPED_FILE": "/var/lib/excalibase-bridges/stopped"},
		{"PROXY_FIREWALL_CONTAINER": "not a name", "PROXY_STOPPED_FILE": "/var/lib/excalibase-bridges/stopped"},
		{"PROXY_FIREWALL_CONTAINER": "excalibase-host-firewall", "PROXY_STOPPED_FILE": "relative/stopped"},
	} {
		settings["PROXY_NETWORKS"] = "excalibase-tenants"
		if _, err := loadConfig(env(settings)); err == nil {
			t.Errorf("%v accepted", settings)
		}
	}
}

// ENGINE_SOCKET_UID=0 claims a rootless engine: the proxy asks it, wherever the setting came from.
func TestLoadConfigAsksTheEngineWhenTheSocketUIDClaimsRootless(t *testing.T) {
	settings := map[string]string{"PROXY_NETWORKS": "excalibase-tenants"}
	if cfg, err := loadConfig(env(settings)); err != nil || cfg.mustBeRootless {
		t.Fatalf("docker: %+v, %v", cfg.mustBeRootless, err)
	}
	settings["ENGINE_SOCKET_UID"] = "0"
	if cfg, err := loadConfig(env(settings)); err != nil || !cfg.mustBeRootless {
		t.Fatalf("uid 0: %+v, %v", cfg.mustBeRootless, err)
	}
}

// What main runs before it serves: a claim of rootless on an engine that is not one stops the proxy.
func TestCheckStartupAsksTheEngine(t *testing.T) {
	for options, want := range map[string]bool{`["name=rootless"]`: true, `[]`: false} {
		engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"SecurityOptions":` + options + `}`))
		}))
		t.Cleanup(engine.Close)
		target, err := url.Parse(engine.URL)
		if err != nil {
			t.Fatal(err)
		}
		handler := engineproxy.NewHandler(engineproxy.Policy{}, target, http.DefaultTransport)
		err = checkStartup(config{mustBeRootless: true}, handler)
		if (err == nil) != want {
			t.Errorf("%s: %v", options, err)
		}
		if err := checkStartup(config{}, handler); err != nil {
			t.Errorf("not claiming rootless: %v", err)
		}
	}
}

// The wording fits every engine that gets here, Docker with the wrong setting too.
func TestCheckStartupDoesNotCallEveryEngineRootfulPodman(t *testing.T) {
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"SecurityOptions":[]}`))
	}))
	t.Cleanup(engine.Close)
	target, err := url.Parse(engine.URL)
	if err != nil {
		t.Fatal(err)
	}
	handler := engineproxy.NewHandler(engineproxy.Policy{}, target, http.DefaultTransport)
	err = checkStartup(config{mustBeRootless: true}, handler)
	if err == nil {
		t.Fatal("accepted")
	}
	for _, want := range []string{"ENGINE_SOCKET_UID=0", "Docker", "ENGINE_SOCKET_UID=1000", "rootful Podman is not supported"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q does not say %q", err, want)
		}
	}
	if strings.HasPrefix(err.Error(), "rootful Podman") {
		t.Errorf("%q calls the engine rootful Podman without knowing", err)
	}
}

// main itself refuses: with the startup check gone from it, the proxy would listen.
func TestServeRefusesAnEngineNotRootlessBeforeListening(t *testing.T) {
	dir, err := os.MkdirTemp("", "proxy")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "e.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	engine := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"SecurityOptions":[]}`))
	}), ReadHeaderTimeout: time.Second}
	go func() { _ = engine.Serve(listener) }()
	t.Cleanup(func() { _ = engine.Close() })

	done := make(chan error, 1)
	go func() {
		done <- serve(env(map[string]string{
			"ENGINE_SOCKET": socket, "ENGINE_SOCKET_UID": "0", "PROXY_NETWORKS": "excalibase-tenants", "LISTEN_ADDR": "127.0.0.1:0",
		}))
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "ENGINE_SOCKET_UID=0") {
			t.Fatalf("serve: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the proxy went on to serve an engine that is not rootless")
	}
}

func TestLoadConfigReadsTheEgressLimiterImagePinnedByDigest(t *testing.T) {
	image := "docker.io/excalibase/egress-limiter:1@sha256:" + strings.Repeat("cd", 32)
	cfg, err := loadConfig(env(map[string]string{"PROXY_NETWORKS": "excalibase-tenants", "PROXY_LIMITER_IMAGES": image}))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg.policy.LimiterImages, []string{image}) {
		t.Fatalf("images = %v", cfg.policy.LimiterImages)
	}
	none, err := loadConfig(env(map[string]string{"PROXY_NETWORKS": "excalibase-tenants"}))
	if err != nil || len(none.policy.LimiterImages) != 0 {
		t.Fatalf("no limiter image means no NET_ADMIN for anyone: %v %v", none.policy.LimiterImages, err)
	}
}

func TestLoadConfigRefusesAnEgressLimiterImageNotPinnedByDigest(t *testing.T) {
	for _, image := range []string{"docker.io/excalibase/egress-limiter:1", "docker.io/excalibase/egress-limiter", "alpine@sha256:abc"} {
		_, err := loadConfig(env(map[string]string{"PROXY_NETWORKS": "excalibase-tenants", "PROXY_LIMITER_IMAGES": image}))
		if err == nil || !strings.Contains(err.Error(), "PROXY_LIMITER_IMAGES") {
			t.Errorf("%s: err = %v, want refused", image, err)
		}
	}
}

func TestLoadConfigReadsTheAppDiskRoot(t *testing.T) {
	base := map[string]string{"PROXY_NETWORKS": "excalibase-tenants", "PROXY_VOLUME_PREFIX": "excalibase-vol-"}
	with := func(extra map[string]string) (config, error) {
		values := map[string]string{}
		for k, v := range base {
			values[k] = v
		}
		for k, v := range extra {
			values[k] = v
		}
		return loadConfig(env(values))
	}
	cfg, err := with(map[string]string{"PROXY_APP_DISK_ROOT": "/srv/excalibase-app-disks", "PROXY_APP_DISK_DIR": "/var/lib/excalibase-app-disks"})
	if err != nil || cfg.policy.AppDiskRoot != "/srv/excalibase-app-disks" || cfg.appDiskDir != "/var/lib/excalibase-app-disks" {
		t.Fatalf("cfg = %+v, err %v", cfg, err)
	}
	if cfg, err = with(nil); err != nil || cfg.policy.AppDiskRoot != "" || cfg.appDiskDir != "" {
		t.Errorf("unset: cfg = %+v, err %v", cfg, err)
	}
	for name, extra := range map[string]map[string]string{
		"root without dir":    {"PROXY_APP_DISK_ROOT": "/srv/d"},
		"dir without root":    {"PROXY_APP_DISK_DIR": "/var/d"},
		"relative root":       {"PROXY_APP_DISK_ROOT": "srv/d", "PROXY_APP_DISK_DIR": "/var/d"},
		"relative dir":        {"PROXY_APP_DISK_ROOT": "/srv/d", "PROXY_APP_DISK_DIR": "var/d"},
		"unclean root":        {"PROXY_APP_DISK_ROOT": "/srv/d/", "PROXY_APP_DISK_DIR": "/var/d"},
		"dot dot root":        {"PROXY_APP_DISK_ROOT": "/srv/../d", "PROXY_APP_DISK_DIR": "/var/d"},
		"the filesystem root": {"PROXY_APP_DISK_ROOT": "/", "PROXY_APP_DISK_DIR": "/var/d"},
		"a root with a comma": {"PROXY_APP_DISK_ROOT": "/srv/a,b", "PROXY_APP_DISK_DIR": "/var/d"},
		"a root with a colon": {"PROXY_APP_DISK_ROOT": "/srv/a:b", "PROXY_APP_DISK_DIR": "/var/d"},
	} {
		if _, err := with(extra); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if _, err := loadConfig(env(map[string]string{"PROXY_NETWORKS": "excalibase-tenants",
		"PROXY_APP_DISK_ROOT": "/srv/d", "PROXY_APP_DISK_DIR": "/var/d"})); err == nil {
		t.Error("an app disk root without a volume prefix was accepted")
	}
	podman := map[string]string{"PROXY_APP_DISK_ROOT": "/srv/d", "PROXY_APP_DISK_DIR": "/var/d", "ENGINE_SOCKET_UID": "0"}
	if _, err := with(podman); err == nil {
		t.Error("an app disk root on rootless Podman, which mounts the option itself, was accepted")
	}
}

func TestLoadConfigRequiresARootForAppDisksOnDockerOnly(t *testing.T) {
	docker := map[string]string{"PROXY_NETWORKS": "excalibase-tenants", "PROXY_VOLUME_PREFIX": "excalibase-vol-", "ENGINE_SOCKET_UID": "1000"}
	cfg, err := loadConfig(env(docker))
	if err != nil || !cfg.policy.RequireAppDiskRoot {
		t.Fatalf("Docker with app volumes and no root: %+v, %v", cfg.policy, err)
	}
	rooted := map[string]string{"PROXY_APP_DISK_ROOT": "/srv/d", "PROXY_APP_DISK_DIR": "/var/d"}
	for k, v := range docker {
		rooted[k] = v
	}
	if cfg, err = loadConfig(env(rooted)); err != nil || cfg.policy.RequireAppDiskRoot {
		t.Errorf("a root is configured: %+v, %v", cfg.policy, err)
	}
	podman := map[string]string{"PROXY_NETWORKS": "excalibase-tenants", "PROXY_VOLUME_PREFIX": "excalibase-vol-", "ENGINE_SOCKET_UID": "0"}
	if cfg, err = loadConfig(env(podman)); err != nil || cfg.policy.RequireAppDiskRoot {
		t.Errorf("rootless Podman needs no root: %+v, %v", cfg.policy, err)
	}
	if cfg, err = loadConfig(env(map[string]string{"PROXY_NETWORKS": "excalibase-tenants"})); err != nil || cfg.policy.RequireAppDiskRoot {
		t.Errorf("no app volumes, nothing to require: %+v, %v", cfg.policy, err)
	}
}

func TestMembersFileSitsBesideTheBridgesFile(t *testing.T) {
	if got := membersPath("/var/lib/excalibase-bridges/networks"); got != "/var/lib/excalibase-bridges/members" {
		t.Fatalf("members file at %s: the firewall reads it beside the bridges file", got)
	}
}

// EXC-965: the function runtimes' ports go beside the bridges file, where the firewall reads them, and only where
// there are function runtimes: an install without them writes no file, and the firewall then lets no function bridge out.
func TestFunctionPortsFileSitsBesideTheBridgesFileWhenThereAreFunctionRuntimes(t *testing.T) {
	if got := functionPortsPath("/var/lib/excalibase-bridges/networks"); got != "/var/lib/excalibase-bridges/functions" {
		t.Fatalf("functions file at %s: the firewall reads it beside the bridges file", got)
	}
	base := map[string]string{"PROXY_NETWORKS": "excalibase-tenants", "PROXY_NETWORK_PREFIX": "excalibase-net-",
		"PROXY_BRIDGE_NETWORKS": "excalibase-tenants", "PROXY_BRIDGES_FILE": "/var/lib/excalibase-bridges/networks"}
	cfg, err := loadConfig(env(base))
	if err != nil {
		t.Fatal(err)
	}
	if publishesFunctionPorts(cfg) {
		t.Fatal("ports published with no function caller")
	}
	base["PROXY_FUNCTION_CALLER"] = "excalibase-provisioning"
	if cfg, err = loadConfig(env(base)); err != nil || !publishesFunctionPorts(cfg) {
		t.Fatalf("no ports published for function runtimes: %v", err)
	}
	delete(base, "PROXY_BRIDGE_NETWORKS")
	delete(base, "PROXY_BRIDGES_FILE")
	if cfg, err = loadConfig(env(base)); err != nil || publishesFunctionPorts(cfg) {
		t.Fatalf("ports published with no firewall to read them: %v", err)
	}
}

func TestTenantMembersAreTheirOwnList(t *testing.T) {
	envMap := map[string]string{"PROXY_NETWORKS": "excalibase-tenants", "PROXY_TENANT_MEMBERS": "excalibase-provisioning, excalibase-auth",
		"PROXY_STATS_CONTAINERS": "excalibase-nats"}
	cfg, err := loadConfig(env(envMap))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg.policy.TenantMembers, []string{"excalibase-provisioning", "excalibase-auth"}) {
		t.Fatalf("members %v: the monitored list must not be one", cfg.policy.TenantMembers)
	}
	envMap["PROXY_TENANT_MEMBERS"] = "not a name"
	if _, err := loadConfig(env(envMap)); err == nil {
		t.Fatal("a member that is no container name was accepted")
	}
}

func TestAFailedReadKeepsTheMembersFileOnlyFor(t *testing.T) {
	failures := 0
	for range membersStaleAfter - 1 {
		failures = nextMembersFailures(failures, errors.New("engine down"))
	}
	if failures >= membersStaleAfter {
		t.Fatalf("%d failures already drop the file", failures)
	}
	failures = nextMembersFailures(failures, errors.New("engine down"))
	if failures < membersStaleAfter {
		t.Fatalf("%d failures keep the file for good", failures)
	}
	if nextMembersFailures(failures, nil) != 0 {
		t.Fatal("a good read does not end the count")
	}
}

func TestLoadConfigReadsTheFunctionCaller(t *testing.T) {
	cfg, err := loadConfig(env(map[string]string{"PROXY_NETWORKS": "n", "PROXY_NETWORK_PREFIX": "excalibase-net-", "PROXY_FUNCTION_CALLER": "excalibase-provisioning"}))
	if err != nil || cfg.policy.FunctionCaller != "excalibase-provisioning" {
		t.Fatalf("caller = %q, err = %v", cfg.policy.FunctionCaller, err)
	}
	for _, caller := range []string{"../p", "p/x", "-p", "p x"} {
		_, err := loadConfig(env(map[string]string{"PROXY_NETWORKS": "n", "PROXY_NETWORK_PREFIX": "excalibase-net-", "PROXY_FUNCTION_CALLER": caller}))
		if err == nil || !strings.Contains(err.Error(), "PROXY_FUNCTION_CALLER") {
			t.Errorf("caller %q: err = %v, want refused", caller, err)
		}
	}
	if _, err := loadConfig(env(map[string]string{"PROXY_NETWORKS": "n", "PROXY_FUNCTION_CALLER": "excalibase-provisioning"})); err == nil {
		t.Error("a function caller without a network prefix must be refused: it would name no network")
	}
}
