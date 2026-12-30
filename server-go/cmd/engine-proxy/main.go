// Command engine-proxy serves provisioning the slice of the Docker or Podman
// API it needs, so provisioning never holds the engine socket itself.
//
//	ENGINE_SOCKET         the engine's API socket (default /var/run/docker.sock)
//	LISTEN_ADDR           where provisioning connects (default :2375)
//	PROXY_NETWORKS        networks containers may join (required, comma-separated)
//	PROXY_NETWORK_PREFIX  per-project networks containers may join (optional)
//	PROXY_VOLUME_PREFIX   named volumes containers may mount (optional; none without it)
//	PROXY_PORT_BIND_IPS   host addresses ports may publish on (default 127.0.0.1)
//	PROXY_RUNTIMES        OCI runtimes containers may ask for (optional, e.g. runsc)
//	PROXY_EDGE_CONTAINER  the edge, the one unmanaged container that may join project networks (optional)
//	PROXY_FUNCTION_CALLER provisioning, the one unmanaged container that may join each project's
//	function runtime network (needs PROXY_NETWORK_PREFIX; optional)
//	PROXY_LIMITER_IMAGES digest-pinned images that may hold NET_ADMIN, only in an app's
//	network namespace, to cap its outbound bandwidth (EXC-899); unset gives NET_ADMIN to nobody.
//	PROXY_NETNS_JOIN_IMAGES digest-pinned images that may join a managed
//	                      container's network namespace (optional; the DocumentDB gateway)
//	PROXY_STATS_CONTAINERS platform containers, by exact name, host monitoring reads stats and state of (optional)
//	PROXY_TENANT_MEMBERS  platform containers, by exact name, that may reach a tenant database across the
//	                      tenants' shared bridge (optional; EXC-683); the CDC watchers do too, by their image
//	PROXY_BRIDGE_NETWORKS and PROXY_BRIDGES_FILE  platform networks whose host bridges the proxy
//	                      writes to the file for the host firewall (optional, together; EXC-683);
//	                      beside it the proxy writes "members", the platform's own containers on the
//	                      PROXY_NETWORKS, the only ones that may reach a tenant database across its bridge,
//	                      and, with PROXY_FUNCTION_CALLER, "functions", each function runtime bridge's TCP ports (EXC-965)
//	PROXY_FIREWALL_CONTAINER and PROXY_STOPPED_FILE  the firewall tenants wait for, and the record of those
//	                      stopped on purpose (optional, together; EXC-683); off when ENGINE_SOCKET_UID is 0,
//	                      rootless Podman, whose bridges live in the user's own namespace
//	PROXY_IMAGE_LOAD_MAX_BYTES and PROXY_BUILT_IMAGE_REGISTRIES  the largest image archive a load may carry,
//	                      and the names of the registry of built images no pull or create may name
//	                      (optional, together; EXC-677); unset refuses every load
//	PROXY_IMAGE_LOAD_TIMEOUT  how long one image load may take, its archive included (a Go duration,
//	                      default 30m); a sender that stalls is cut off then
package main

import (
	"context"
	"errors"
	"fmt"
	"k8s.io/apimachinery/pkg/util/validation"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/engineproxy"
	"github.com/excalibase/provisioning-poc/internal/httplimit"
	"github.com/excalibase/provisioning-poc/internal/memlimit"
)

// containerPrefix is the name every provisioned container starts with.
const containerPrefix = "excalibase-"

var containerName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

type config struct {
	socket string
	listen string
	policy engineproxy.Policy
	// bridgeNetworks are written with their host bridges to bridgesFile.
	bridgeNetworks []string
	bridgesFile    string
	restarts       *engineproxy.Restarts
	// appDiskDir is where the app disks' root is mounted in this container (Docker, EXC-844).
	appDiskDir string
	// mustBeRootless: the settings claim rootless Podman, so the engine has to say so too.
	mustBeRootless bool
	// imageLoadTimeout is one image load's whole time (EXC-677).
	imageLoadTimeout time.Duration
}

// memoryShare is the percent of the container's memory the Go runtime aims to stay under,
// leaving room for what it cannot collect.
const memoryShare = 80

// bridgesEvery is how often the bridges file is rewritten: a network
// re-created by compose gets a new bridge.
const bridgesEvery = 15 * time.Second

// membersEvery is how often the members file is rewritten: a watcher that starts, or a platform container
// recreated, is let through within this and the firewall's next look. A dial sends again 1, 3 and 7 seconds
// in, so one made in between is slow rather than refused (EXC-683).
const membersEvery = 2 * time.Second

// membersStaleAfter is how many failed reads in a row keep the file as it was, half a minute of them. A longer failure
// writes what could be read, none for a network that cannot: an address that left must not stay let through.
const membersStaleAfter = 15

// membersFileName is written in the bridges file's directory, which the firewall mounts.
const membersFileName = "members"

// membersPath is where the platform's containers on the tenant networks are written.
func membersPath(bridgesFile string) string {
	return filepath.Join(filepath.Dir(bridgesFile), membersFileName)
}

// functionPortsPath is where the function runtimes' bridges and their ports are written (EXC-965).
func functionPortsPath(bridgesFile string) string {
	return filepath.Join(filepath.Dir(bridgesFile), engineproxy.FunctionPortsFileName)
}

// publishesFunctionPorts: there are function runtimes, and a firewall reading beside the bridges file.
func publishesFunctionPorts(cfg config) bool {
	return cfg.bridgesFile != "" && cfg.policy.FunctionCaller != ""
}

// rootlessAttempts bounds, in seconds, the wait for the engine to answer whether it is rootless.
const rootlessAttempts = 30

func main() {
	if err := serve(os.Getenv); err != nil {
		log.Fatalf("engine proxy: %v", err)
	}
}

// serve runs the proxy until it cannot.
func serve(getenv func(string) string) error {
	cfg, err := loadConfig(getenv)
	if err != nil {
		return err
	}
	if limit, ok := memlimit.Apply(memoryShare, getenv("GOMEMLIMIT")); ok {
		log.Printf("engine proxy: soft memory limit %d bytes, %d%% of the container's", limit, memoryShare)
	}
	if _, err := os.Stat(cfg.socket); err != nil {
		return fmt.Errorf("engine socket: %w", err)
	}
	dial := func(ctx context.Context) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, "unix", cfg.socket)
	}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return dial(ctx) },
	}
	target := &url.URL{Scheme: "http", Host: "engine"}
	handler := engineproxy.NewHandler(cfg.policy, target, transport).WithUpgradeDial(dial).WithImageLoadTimeout(cfg.imageLoadTimeout)
	if err := checkStartup(cfg, handler); err != nil {
		return err
	}
	if cfg.appDiskDir != "" {
		if err := serveAppDisks(handler, cfg.appDiskDir); err != nil {
			return err
		}
	}
	if cfg.bridgesFile != "" {
		go publishBridges(handler, cfg.bridgeNetworks, cfg.bridgesFile)
		go publishLines("platform members", func(ctx context.Context) ([]string, error) {
			return handler.ResolveMembers(ctx, cfg.policy.Networks)
		}, membersPath(cfg.bridgesFile))
	}
	if publishesFunctionPorts(cfg) {
		go publishLines("function runtime ports", handler.ResolveFunctionPorts, functionPortsPath(cfg.bridgesFile))
	}
	if cfg.restarts != nil {
		if handler, err = handler.WithRestarts(*cfg.restarts); err != nil {
			return err
		}
		go handler.SuperviseRestarts(context.Background())
	}
	server := &http.Server{
		Addr:              cfg.listen,
		Handler:           handler,
		ReadHeaderTimeout: httplimit.HeaderTime,
		MaxHeaderBytes:    httplimit.HeaderBytes,
	}
	log.Printf("engine proxy: %s -> %s, networks %v prefix %q", cfg.listen, cfg.socket, cfg.policy.Networks, cfg.policy.NetworkPrefix)
	listener, err := listen(cfg.listen)
	if err != nil {
		return err
	}
	if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// checkStartup is what must hold before the proxy serves. ENGINE_SOCKET_UID=0
// exempts an install from the host firewall, and only rootless Podman's bridges
// are safe without it (EXC-683), so the engine has to say it is rootless. An
// engine that does not answer yet gets a moment.
func checkStartup(cfg config, handler *engineproxy.Handler) error {
	if !cfg.mustBeRootless {
		return nil
	}
	var rootless bool
	var err error
	for attempt := 0; attempt < rootlessAttempts; attempt++ {
		if rootless, err = handler.EngineRootless(context.Background()); err == nil {
			break
		}
		time.Sleep(time.Second)
	}
	if err != nil {
		return fmt.Errorf("ENGINE_SOCKET_UID=0 claims rootless Podman, and the engine does not answer: %w", err)
	}
	if !rootless {
		return errors.New("ENGINE_SOCKET_UID=0 claims rootless Podman, and this engine runs as root, so nothing would guard the host " +
			"from tenant containers. On Docker, set ENGINE_SOCKET_UID=1000 (./init.sh writes it); rootful Podman is not supported, so use rootless Podman or Docker")
	}
	return nil
}

// serveAppDisks makes the proxy keep each app disk in a directory of its own under dir, which must be
// mounted noexec, nosuid and nodev, and clears what an earlier run left half done. Without these
// checks an app disk would be executable on Docker without anyone noticing.
func serveAppDisks(handler *engineproxy.Handler, dir string) error {
	remapped, err := handler.EngineUsernsRemapped(context.Background())
	if err != nil {
		return fmt.Errorf("read the engine's security options: %w", err)
	}
	if remapped {
		return errors.New("the engine remaps user ids (userns-remap); app disks in host directories are not supported with it")
	}
	disks, err := engineproxy.OpenDiskDirs(dir, engineproxy.RequireNoexecFile)
	if err != nil {
		return err
	}
	handler.WithDiskDirs(disks)
	if err := handler.SweepDiskDirs(context.Background()); err != nil {
		log.Printf("engine proxy: sweep app disk directories: %v", err)
	}
	return nil
}

// publishBridges keeps the host firewall's bridges file current. A network it
// cannot name is left out and logged; the firewall refuses to report healthy
// without it.
func publishBridges(handler *engineproxy.Handler, networks []string, path string) {
	for {
		lines, err := handler.ResolveBridges(context.Background(), networks)
		if err != nil {
			log.Printf("engine proxy: host bridges: %v", err)
		}
		if err := engineproxy.WriteBridges(path, lines); err != nil {
			log.Printf("engine proxy: write %s: %v", path, err)
		}
		time.Sleep(bridgesEvery)
	}
}

// publishLines keeps a file the firewall reads current: the platform's containers on the tenant networks, or
// the function runtimes' ports. A read that fails keeps the file for a few tries, then writes what it could
// read: the firewall never learns of a line by guessing, and never keeps one the engine can no longer vouch for.
func publishLines(what string, resolve func(context.Context) ([]string, error), path string) {
	failures := 0
	for {
		lines, err := resolve(context.Background())
		failures = nextMembersFailures(failures, err)
		if err != nil {
			log.Printf("engine proxy: %s: %v", what, err)
		}
		if err == nil || failures >= membersStaleAfter {
			if err := engineproxy.WriteBridges(path, lines); err != nil {
				log.Printf("engine proxy: write %s: %v", path, err)
			}
		}
		time.Sleep(membersEvery)
	}
}

// nextMembersFailures counts the reads that failed in a row.
func nextMembersFailures(failures int, err error) int {
	if err == nil {
		return 0
	}
	return failures + 1
}

// restartsSetting reads the guard on tenant restarts: both settings or neither.
func restartsSetting(getenv func(string) string) (*engineproxy.Restarts, error) {
	firewall := strings.TrimSpace(getenv("PROXY_FIREWALL_CONTAINER"))
	file := strings.TrimSpace(getenv("PROXY_STOPPED_FILE"))
	if (firewall == "") != (file == "") {
		return nil, errors.New("PROXY_FIREWALL_CONTAINER and PROXY_STOPPED_FILE go together")
	}
	if firewall == "" {
		return nil, nil
	}
	if !containerName.MatchString(firewall) {
		return nil, fmt.Errorf("PROXY_FIREWALL_CONTAINER %q is not a container name", firewall)
	}
	if !filepath.IsAbs(file) {
		return nil, fmt.Errorf("PROXY_STOPPED_FILE %q must be an absolute path", file)
	}
	if getenv("ENGINE_SOCKET_UID") == "0" {
		return nil, nil
	}
	return &engineproxy.Restarts{FirewallContainer: firewall, StoppedFile: file}, nil
}

// appDiskSetting reads where Docker keeps app disks (EXC-844): the host path the engine binds them
// from, and the same directory as this container sees it; both or neither. Rootless Podman has
// per-mount noexec and needs none of it.
func appDiskSetting(getenv func(string) string, volumePrefix string) (hostRoot, dir string, err error) {
	hostRoot, dir = getenv("PROXY_APP_DISK_ROOT"), getenv("PROXY_APP_DISK_DIR")
	if hostRoot == "" && dir == "" {
		return "", "", nil
	}
	if hostRoot == "" || dir == "" {
		return "", "", errors.New("PROXY_APP_DISK_ROOT and PROXY_APP_DISK_DIR go together")
	}
	for key, value := range map[string]string{"PROXY_APP_DISK_ROOT": hostRoot, "PROXY_APP_DISK_DIR": dir} {
		if !filepath.IsAbs(value) || filepath.Clean(value) != value || value == "/" || strings.ContainsAny(value, ",:") {
			return "", "", fmt.Errorf("%s %q must be a clean absolute path below /, without ',' or ':'", key, value)
		}
	}
	if volumePrefix == "" {
		return "", "", errors.New("PROXY_APP_DISK_ROOT needs PROXY_VOLUME_PREFIX: there are no app disks without it")
	}
	if getenv("ENGINE_SOCKET_UID") == "0" {
		return "", "", errors.New("PROXY_APP_DISK_ROOT is for Docker; rootless Podman mounts a disk noexec itself")
	}
	return hostRoot, dir, nil
}

// bridgesSetting reads the networks whose bridges the proxy writes down, and where.
func bridgesSetting(getenv func(string) string) ([]string, string, error) {
	networks := splitList(getenv("PROXY_BRIDGE_NETWORKS"))
	path := strings.TrimSpace(getenv("PROXY_BRIDGES_FILE"))
	if (len(networks) == 0) != (path == "") {
		return nil, "", errors.New("PROXY_BRIDGE_NETWORKS and PROXY_BRIDGES_FILE go together")
	}
	if path != "" && !filepath.IsAbs(path) {
		return nil, "", fmt.Errorf("PROXY_BRIDGES_FILE %q must be an absolute path", path)
	}
	for _, network := range networks {
		if !containerName.MatchString(network) {
			return nil, "", fmt.Errorf("PROXY_BRIDGE_NETWORKS %q is not a network name", network)
		}
	}
	return networks, path, nil
}

// requiresAppDiskRoot is true on Docker (not rootless Podman, uid 0, which mounts the option itself)
// when volumes are admitted but no root is set.
func requiresAppDiskRoot(appDiskRoot, volumePrefix, socketUID string) bool {
	return appDiskRoot == "" && volumePrefix != "" && socketUID != "0"
}

func loadConfig(getenv func(string) string) (config, error) {
	networks := splitList(getenv("PROXY_NETWORKS"))
	if len(networks) == 0 {
		return config{}, errors.New("PROXY_NETWORKS is required: the networks provisioned containers may join")
	}
	networkPrefix, err := scopedPrefix(getenv, "PROXY_NETWORK_PREFIX")
	if err != nil {
		return config{}, err
	}
	volumePrefix, err := scopedPrefix(getenv, "PROXY_VOLUME_PREFIX")
	if err != nil {
		return config{}, err
	}
	edge := getenv("PROXY_EDGE_CONTAINER")
	if edge != "" && !containerName.MatchString(edge) {
		return config{}, fmt.Errorf("PROXY_EDGE_CONTAINER %q is not a container name", edge)
	}
	functionCaller := getenv("PROXY_FUNCTION_CALLER")
	if functionCaller != "" && !containerName.MatchString(functionCaller) {
		return config{}, fmt.Errorf("PROXY_FUNCTION_CALLER %q is not a container name", functionCaller)
	}
	if functionCaller != "" && networkPrefix == "" {
		return config{}, errors.New("PROXY_FUNCTION_CALLER needs PROXY_NETWORK_PREFIX: the runtime networks are named under it")
	}
	aliases, err := edgeAliases(getenv("PROXY_EDGE_ALIASES"), edge)
	if err != nil {
		return config{}, err
	}
	joinImages, err := digestPinned(getenv, "PROXY_NETNS_JOIN_IMAGES")
	if err != nil {
		return config{}, err
	}
	limiterImages, err := digestPinned(getenv, "PROXY_LIMITER_IMAGES")
	if err != nil {
		return config{}, err
	}
	cdcNetwork, cdcImages, err := busNetwork(getenv, networks, networkPrefix)
	if err != nil {
		return config{}, err
	}
	monitored := splitList(getenv("PROXY_STATS_CONTAINERS"))
	for _, name := range monitored {
		if !containerName.MatchString(name) {
			return config{}, fmt.Errorf("PROXY_STATS_CONTAINERS %q is not a container name", name)
		}
	}
	members := splitList(getenv("PROXY_TENANT_MEMBERS"))
	for _, name := range members {
		if !containerName.MatchString(name) {
			return config{}, fmt.Errorf("PROXY_TENANT_MEMBERS %q is not a container name", name)
		}
	}
	hostPorts, err := hostPortRange(getenv("PROXY_HOST_PORTS"))
	if err != nil {
		return config{}, err
	}
	bridgeNetworks, bridgesFile, err := bridgesSetting(getenv)
	if err != nil {
		return config{}, err
	}
	restarts, err := restartsSetting(getenv)
	if err != nil {
		return config{}, err
	}
	appDiskRoot, appDiskDir, err := appDiskSetting(getenv, volumePrefix)
	if err != nil {
		return config{}, err
	}
	imageLoadMax, builtRegistries, err := imageLoadSetting(getenv)
	if err != nil {
		return config{}, err
	}
	imageLoadTimeout, err := imageLoadTimeoutSetting(getenv)
	if err != nil {
		return config{}, err
	}
	bindIPs := splitList(getenv("PROXY_PORT_BIND_IPS"))
	// Where tenants wait for the firewall, project networks must also be ones it covers (EXC-687).
	fenceProjectBridges := restarts != nil
	if len(bindIPs) == 0 {
		bindIPs = []string{"127.0.0.1"}
	}
	return config{
		socket: envOr(getenv, "ENGINE_SOCKET", "/var/run/docker.sock"),
		listen: envOr(getenv, "LISTEN_ADDR", ":2375"),
		policy: engineproxy.Policy{
			ManagedLabel:    engineproxy.ManagedLabel,
			Networks:        networks,
			NetworkPrefix:   networkPrefix,
			VolumePrefix:    volumePrefix,
			PortBindIPs:     bindIPs,
			HostPorts:       hostPorts,
			Runtimes:        splitList(getenv("PROXY_RUNTIMES")),
			ContainerPrefix: containerPrefix,
			EdgeContainer:   edge,
			FunctionCaller:  functionCaller,
			EdgeAliases:     aliases,
			NetnsJoinImages: joinImages,
			LimiterImages:   limiterImages,
			CDCNetwork:      cdcNetwork,
			CDCImages:       cdcImages,
			StatsContainers: monitored,
			AppDiskRoot:     appDiskRoot,
			// Docker (not rootless Podman, which mounts the option itself) with volumes and no root.
			RequireAppDiskRoot: requiresAppDiskRoot(appDiskRoot, volumePrefix, getenv("ENGINE_SOCKET_UID")),
			TenantMembers:      members,

			FenceProjectBridges:  fenceProjectBridges,
			ImageLoadMax:         imageLoadMax,
			BuiltImageRegistries: builtRegistries,
		},
		bridgeNetworks: bridgeNetworks,
		bridgesFile:    bridgesFile,
		restarts:       restarts,
		appDiskDir:     appDiskDir,
		mustBeRootless: getenv("ENGINE_SOCKET_UID") == "0",

		imageLoadTimeout: imageLoadTimeout,
	}, nil
}

// busNetwork reads the network CDC watchers reach NATS on (EXC-612) and the
// digest-pinned images admitted to it; one without the other is refused, and
// so is a network every container may join.
func busNetwork(getenv func(string) string, networks []string, networkPrefix string) (string, []string, error) {
	network := strings.TrimSpace(getenv("PROXY_CDC_NETWORK"))
	images, err := digestPinned(getenv, "PROXY_CDC_IMAGES")
	if err != nil {
		return "", nil, err
	}
	if (network == "") != (len(images) == 0) {
		return "", nil, errors.New("PROXY_CDC_NETWORK and PROXY_CDC_IMAGES go together: the bus network admits only the watcher image")
	}
	if slices.Contains(networks, network) || (network != "" && networkPrefix != "" && strings.HasPrefix(network, networkPrefix)) {
		return "", nil, fmt.Errorf("PROXY_CDC_NETWORK %q is one every container may join (PROXY_NETWORKS or PROXY_NETWORK_PREFIX)", network)
	}
	return network, images, nil
}

// edgeAliases reads the hostnames the edge may answer to on project networks; they need the edge.
func edgeAliases(raw, edge string) ([]string, error) {
	aliases := splitList(raw)
	if len(aliases) > 0 && edge == "" {
		return nil, errors.New("PROXY_EDGE_ALIASES needs PROXY_EDGE_CONTAINER: only the edge may take a name")
	}
	for _, alias := range aliases {
		if problems := validation.IsDNS1123Subdomain(alias); len(problems) > 0 {
			return nil, fmt.Errorf("PROXY_EDGE_ALIASES: %q is not a hostname: %s", alias, strings.Join(problems, "; "))
		}
	}
	return aliases, nil
}

// hostPortRange reads "low-high", the host ports tenants may be published
// on by number; unset admits none. Privileged ports are never admitted.
func hostPortRange(raw string) (engineproxy.HostPortRange, error) {
	if strings.TrimSpace(raw) == "" {
		return engineproxy.HostPortRange{}, nil
	}
	lowRaw, highRaw, found := strings.Cut(raw, "-")
	low, lowErr := strconv.Atoi(strings.TrimSpace(lowRaw))
	high, highErr := strconv.Atoi(strings.TrimSpace(highRaw))
	if !found || lowErr != nil || highErr != nil || low < 1024 || high > 65535 || high < low {
		return engineproxy.HostPortRange{}, fmt.Errorf("PROXY_HOST_PORTS %q is not a range of unprivileged ports like 30000-30999", raw)
	}
	return engineproxy.HostPortRange{Low: low, High: high}, nil
}

// scopedPrefix reads a per-project name prefix. It must extend the container
// prefix past a hyphen-ended segment other than "platform", so it cannot match
// the platform's own networks or volumes.
func scopedPrefix(getenv func(string) string, key string) (string, error) {
	prefix := getenv(key)
	if prefix == "" {
		return "", nil
	}
	if !strings.HasPrefix(prefix, containerPrefix) || len(prefix) <= len(containerPrefix) ||
		!strings.HasSuffix(prefix, "-") || strings.HasPrefix(prefix, containerPrefix+"platform") {
		return "", fmt.Errorf("%s %q must extend %q with a project segment ending in '-'", key, prefix, containerPrefix)
	}
	return prefix, nil
}

// pinnedImage is a registry-qualified image reference fixed by its digest. A
// tag may sit beside the digest, name:tag@sha256:..., for the reader's sake;
// the digest alone decides what runs.
var pinnedImage = regexp.MustCompile(`^[a-z0-9.-]+(:[0-9]+)?/[^@\s:]+(:[A-Za-z0-9_][A-Za-z0-9_.-]{0,127})?@sha256:[0-9a-f]{64}$`)

// digestPinned reads a list of images, each pinned by digest: a tag would let
// the bits that are admitted change without the setting changing.
func digestPinned(getenv func(string) string, key string) ([]string, error) {
	images := splitList(getenv(key))
	for _, image := range images {
		if !pinnedImage.MatchString(image) {
			return nil, fmt.Errorf("%s: %q must be a registry-qualified image pinned by digest (name@sha256:...)", key, image)
		}
	}
	return images, nil
}

func envOr(getenv func(string) string, key, fallback string) string {
	if value := getenv(key); value != "" {
		return value
	}
	return fallback
}

func splitList(raw string) []string {
	var out []string
	for _, item := range strings.Split(raw, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}
