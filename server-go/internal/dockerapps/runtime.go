package dockerapps

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

const (
	// appPidsLimit stops a fork bomb from taking the host's process table.
	appPidsLimit = int64(1024)
	// managedPrefix is what the engine proxy requires of every name it creates.
	managedPrefix = "excalibase-"
	// defaultMinReady is Kubernetes' minReadySeconds for apps.
	defaultMinReady     = 10 * time.Second
	defaultPollInterval = 2 * time.Second
	// defaultCrashRestarts fails a rollout once a container has restarted this often (the crash-loop limit on Kubernetes).
	defaultCrashRestarts = 3
	appStopSeconds       = 30
	toolCheckTimeout     = time.Minute
)

// ProjectScopes maps a project to its scope ("namespace"): on a single host
// that is the id of the project's database container.
type ProjectScopes interface {
	ProjectOf(namespace string) (string, error)
	NamespaceOf(projectID string) (string, error)
}

// ContainerDatabases names, by their scope, the databases of a project's container besides its first one.
type ContainerDatabases interface {
	OtherDatabasesOf(ctx context.Context, projectID string) ([]string, error)
}

// Options are the operator's single-host settings; New refuses any missing one.
type Options struct {
	// NetworkPrefix and VolumePrefix are the engine proxy's PROXY_NETWORK_PREFIX and PROXY_VOLUME_PREFIX.
	NetworkPrefix, VolumePrefix string
	// EdgeContainer is the edge's container name (the proxy's PROXY_EDGE_CONTAINER);
	// EdgeTLSAddress is where provisioning reaches its HTTPS listener.
	EdgeContainer, EdgeTLSAddress string
	// EdgeIssuesLocally: the edge signs with its own CA (EXCALIBASE_TLS=internal), which
	// cannot fail; EdgeRoots verifies what it serves otherwise (nil: the system's roots).
	EdgeIssuesLocally bool
	EdgeRoots         *x509.CertPool
	// EdgeAliases are the platform's hostnames (api., studio., files.<domain>): on a project network
	// they name the edge, so an app calling the platform by its public name reaches it (EXC-608).
	EdgeAliases []string
	// EdgeCA reads the root of the edge's own CA, which apps are given when EdgeIssuesLocally.
	EdgeCA func(context.Context) ([]byte, error)
	// RoutesDir holds the edge's route files and each app's runtime record.
	RoutesDir string
	// SandboxRuntime is the OCI runtime apps run under; empty is the operator's opt-out.
	SandboxRuntime string
	// TmpPercent is the size of an app's /tmp as a percentage of its memory limit (APP_TMP_PERCENT;
	// zero takes DefaultTmpPercent). Apps run with a read-only root, so /tmp and their disk are
	// what they may write (EXC-732).
	TmpPercent int
	// TmpCopyUp keeps an image's own files in a VOLUME directory under its tmpfs; set on Podman,
	// whose tmpfs supports tmpcopyup. Docker rejects the option, so there the tmpfs starts empty.
	TmpCopyUp bool
	// DiskNoexec mounts an app disk noexec, nosuid and nodev, so a file the app writes there cannot be run
	// (EXC-844). Set on Podman, which takes the option per mount; Docker has no such option.
	DiskNoexec bool
	// DiskRoot is the host directory (as the engine sees it) under which each app disk is a directory of
	// its own, on a mount the installer made noexec, nosuid and nodev: Docker has no per-mount option, so
	// the disk's volume is a bind of that directory (EXC-844). Empty on Podman, which uses DiskNoexec.
	DiskRoot string
	// LogMaxSize and LogMaxFiles rotate each app container's log (APP_LOG_MAX_SIZE, APP_LOG_MAX_FILES;
	// empty and zero take DefaultLogMaxSize and DefaultLogMaxFiles).
	LogMaxSize  string
	LogMaxFiles int
	// Egress gives project networks a gateway; Isolate (Podman) keeps such a bridge off the others.
	Egress, Isolate bool
	// HostFirewall: the bundle's firewall guards bridges named under its wildcard (EXC-687).
	HostFirewall bool
	// AcceptUnguardedEgress is the operator's yes to egress where no firewall can guard it: rootless Podman.
	AcceptUnguardedEgress bool
	// Userns is APP_USERNS: auto, per-app or shared (empty is shared). Per-app applies to
	// unsandboxed apps on rootless Podman only. UsernsRangeSize and UsernsFirstBase set the
	// ranges (zero: 65536 ids each, after the shared 65536); only tests change them.
	Userns                           string
	UsernsRangeSize, UsernsFirstBase uint32
	ProbeBinary                      []byte
	// EgressLimiterImage is the digest-pinned image that sets an app's outbound bandwidth cap with tc,
	// from a container in the app's network namespace (APP_EGRESS_LIMITER_IMAGE). Empty: an app that
	// needs a cap is refused.
	EgressLimiterImage string
	ToolsImage         string
	Route              apphost.Route
	ReservedHosts      []string
	Projects           ProjectScopes
	// ContainerDatabases are the other databases of a project's container, which its network takes too
	// (EXC-946); nil keeps each project network to its first database.
	ContainerDatabases ContainerDatabases
	// MinReady is how long a container must stay ready to count (DefaultMinReady in production).
	// PollInterval and CrashRestarts tune the rollout watch; zero takes the defaults.
	PollInterval, MinReady time.Duration
	// AliasDrain is how long a blue-green flip waits, once the edge has moved, before the copies that stopped
	// serving lose the app's name on the project network, so a request still in flight to them finishes;
	// zero takes DefaultAliasDrain, the 30 s an app is given to stop (appStopSeconds): Kubernetes' pods get its
	// default grace period of the same length, and the app's stop timeout here is not configurable either.
	AliasDrain    time.Duration
	CrashRestarts int
}

// Runtime is the app runtime of a single Docker or Podman host.
type Runtime struct {
	engine Engine
	opts   Options
	// functions is the per-project function runtime, set when one is wired (EXC-965); nil otherwise.
	functions *FunctionRuntime
	// built is the registry of git-built images this host loads from (built_images.go); nil where builds are off.
	built BuiltImages
	// mu serialises the per-app records and route files.
	mu sync.Mutex
	// writeRoute puts an ended route's file in place; writeAtomically unless a test says otherwise.
	writeRoute func(path string, content []byte) error
	// execDisks is what the last reconcile found with a disk that is not noexec (exec_disks.go).
	execDisksMu sync.Mutex
	execScan    ExecDiskScan
	// probeMu serialises making the probe volume.
	probeMu sync.Mutex
	// aliasLocks holds a lock per app over deciding which copies answer to its name and moving it (see lockAliases).
	aliasLocks sync.Map
	// networkMu serialises making, remaking and removing project networks.
	networkMu sync.Mutex
	// unnamed are the databases seen on a network without the name Alpine apps need (see joinDatabase).
	unnamed sync.Map
	// isolation is what VerifyEngine found about project networks and the host (EXC-676).
	isolationMu sync.Mutex
	isolation   hostIsolation
	// usernsMu serialises deciding apps' user ranges, and guards what startup decided (userns).
	usernsMu sync.Mutex
	userns   usernsPlan
	// shaped is the engine start each capped container was last shaped for, by container id.
	shapedMu sync.Mutex
	shaped   map[string]string
	// shapeLocks holds one mutex per container id (egress_limit.go).
	shapeLocks sync.Map
	// limiterPullMu guards pulling the limiter image once.
	limiterPullMu sync.Mutex
	limiterPulled bool
	// aliasWork counts the alias moves and closed canaries' removals still waiting out their drain.
	aliasWork sync.WaitGroup
	// warn reports what an operator should know but a deploy survives; log.Printf unless a test says otherwise.
	warn func(format string, args ...any)
}

// logSizePattern is what the engine reads as a log size: digits and k, m or g.
var logSizePattern = regexp.MustCompile(`^[1-9][0-9]*[kmg]$`)

// DefaultTmpPercent is the share of an app's memory limit its /tmp may take.
const DefaultTmpPercent = 25

func New(engine Engine, opts Options) (*Runtime, error) {
	if engine == nil {
		return nil, errors.New("app hosting on a single host needs the engine")
	}
	if err := opts.validate(); err != nil {
		return nil, err
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = defaultPollInterval
	}
	if opts.AliasDrain <= 0 {
		opts.AliasDrain = DefaultAliasDrain
	}
	if opts.CrashRestarts <= 0 {
		opts.CrashRestarts = defaultCrashRestarts
	}
	if opts.LogMaxSize == "" {
		opts.LogMaxSize = DefaultLogMaxSize
	}
	if opts.LogMaxFiles == 0 {
		opts.LogMaxFiles = DefaultLogMaxFiles
	}
	if opts.TmpPercent == 0 {
		opts.TmpPercent = DefaultTmpPercent
	}
	return &Runtime{engine: engine, opts: opts, warn: log.Printf, writeRoute: writeAtomically}, nil
}

// DefaultAliasDrain is what AliasDrain is when unset.
const DefaultAliasDrain = appStopSeconds * time.Second

// DefaultMinReady is what the wiring passes for MinReady.
const DefaultMinReady = defaultMinReady

func (o Options) validate() error {
	for setting, prefix := range map[string]string{"network prefix": o.NetworkPrefix, "volume prefix": o.VolumePrefix} {
		if !strings.HasPrefix(prefix, managedPrefix) || len(prefix) <= len(managedPrefix) || !strings.HasSuffix(prefix, "-") ||
			strings.HasPrefix(prefix, managedPrefix+"platform") {
			return fmt.Errorf("the %s %q must extend %q with a segment ending in '-'", setting, prefix, managedPrefix)
		}
	}
	if err := o.validateDiskRoot(); err != nil {
		return err
	}
	if o.TmpPercent < 0 || o.TmpPercent > 100 {
		return fmt.Errorf("the /tmp percentage of the memory limit must be from 1 to 100, not %d", o.TmpPercent)
	}
	if o.LogMaxFiles < 0 || o.LogMaxFiles > 100 || !logSizePattern.MatchString(o.LogMaxSize) && o.LogMaxSize != "" {
		return fmt.Errorf("the log rotation %q x %d must be a size like 5m and from 1 to 100 files", o.LogMaxSize, o.LogMaxFiles)
	}
	required := map[string]string{
		"edge container": o.EdgeContainer, "edge TLS address": o.EdgeTLSAddress, "routes directory": o.RoutesDir,
		"disk tools image": o.ToolsImage, "app domain": o.Route.Domain,
	}
	for setting, value := range required {
		if value == "" {
			return fmt.Errorf("app hosting on a single host needs the %s", setting)
		}
	}
	if len(o.ProbeBinary) == 0 {
		return errors.New("app hosting on a single host needs the readiness probe binary")
	}
	if o.Projects == nil {
		return errors.New("app hosting on a single host needs the project lookup")
	}
	return checkWritable(o.RoutesDir)
}

func checkWritable(dir string) error {
	probe, err := os.CreateTemp(dir, ".write-check-")
	if err != nil {
		return fmt.Errorf("the routes directory %s is not writable: %w", dir, err)
	}
	name := probe.Name()
	if err := errors.Join(probe.Close(), os.Remove(name)); err != nil {
		return fmt.Errorf("the routes directory %s: %w", dir, err)
	}
	return nil
}

// VerifyEngine refuses an engine without the sandbox runtime apps are configured to run under.
func (r *Runtime) VerifyEngine(ctx context.Context) error {
	info, err := r.engine.Info(ctx)
	if err != nil {
		return fmt.Errorf("read the engine's runtimes: %w", err)
	}
	if _, ok := info.Runtimes[r.opts.SandboxRuntime]; r.opts.SandboxRuntime != "" && !ok {
		names := make([]string, 0, len(info.Runtimes))
		for name := range info.Runtimes {
			names = append(names, name)
		}
		return fmt.Errorf("the engine has no %q runtime (it has %s): install gVisor, or set APP_SANDBOX_RUNTIME=none to run apps without a sandbox",
			r.opts.SandboxRuntime, strings.Join(names, ", "))
	}
	if _, err := r.runTool(ctx, k8s.DiskJobOptions{Timeout: toolCheckTimeout}, nil, nil, []string{"true"}); err != nil {
		return fmt.Errorf("the disk tools image %s does not run here (APP_DISK_TOOLS_IMAGE): %w", r.opts.ToolsImage, err)
	}
	if err := r.verifyNames(ctx); err != nil {
		return err
	}
	return r.verifyUserns(ctx)
}

// verifyNames: apps reach their database by its container name through the
// engine's resolver, which gVisor's own network stack cannot reach. The check
// network is made as project networks are, so it also finds their host isolation.
func (r *Runtime) verifyNames(ctx context.Context) error {
	check := r.opts.NetworkPrefix + "check-" + shortHash(fmt.Sprint(time.Now().UnixNano()), 8)
	if err := r.makeCheckNetwork(ctx, check); err != nil {
		return fmt.Errorf("create a network to check name resolution: %w", err)
	}
	defer func() { _ = r.engine.NetworkRemove(context.WithoutCancel(ctx), check) }()
	// The tool asks the resolver for its own name (no search domain), as an app asks for its database's.
	tool := toolContainer{name: "excalibase-app-disk-tool-" + strings.TrimPrefix(check, r.opts.NetworkPrefix), network: check}
	if _, err := r.runToolOn(ctx, k8s.DiskJobOptions{Timeout: toolCheckTimeout}, tool, []string{"nslookup", tool.name + "."}); err != nil {
		return fmt.Errorf("a container under runtime %q cannot resolve container names, so apps could not reach their database: "+
			"configure gVisor with --network=host (sudo runsc install -- --network=host), or set APP_SANDBOX_RUNTIME=none: %w",
			r.opts.SandboxRuntime, err)
	}
	return nil
}

// IsPodman tells the wiring whether the engine is Podman, whose bridges need the isolate option.
func IsPodman(ctx context.Context, engine Engine) (bool, error) {
	version, err := engine.ServerVersion(ctx)
	if err != nil {
		return false, fmt.Errorf("read the engine's version: %w", err)
	}
	for _, component := range version.Components {
		if strings.Contains(strings.ToLower(component.Name), "podman") {
			return true, nil
		}
	}
	return false, nil
}

func (o Options) validateDiskRoot() error {
	if o.DiskRoot == "" {
		return nil
	}
	if o.DiskNoexec {
		return errors.New("an app disk root and Podman's noexec mount option are two ways to the same thing; set one")
	}
	if !filepath.IsAbs(o.DiskRoot) || filepath.Clean(o.DiskRoot) != o.DiskRoot || o.DiskRoot == "/" || strings.ContainsAny(o.DiskRoot, ",:") {
		return fmt.Errorf("the app disk root %q must be a clean absolute path below /, without ',' or ':'", o.DiskRoot)
	}
	return nil
}
