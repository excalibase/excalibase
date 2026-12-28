//go:build integration

package dockerapps

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/volume"
	"github.com/docker/docker/client"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/engineproxy"
	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// Run: go test -tags=integration ./internal/dockerapps/ -run TestRealEngine -v
// The runtime drives the real engine through the real engine proxy, so every
// call it makes is one the proxy admits.

// Mirrored: CI pulls Docker Hub images from its mirror (EXC-881); elsewhere the name is unchanged.
var itBusybox = imagepull.Mirrored("docker.io/library/busybox@sha256:bdf57e528e45e4433820e045b29b4597825a1c9e38353532d90a01445013f82e")

// itValkey is the catalog template's image: it starts as root and steps down.
var itValkey = imagepull.Mirrored("docker.io/valkey/valkey@sha256:2d04268dfa26ab31cfa3fdc538866e76438b2d00e41db41b8cb86d780ac5a416")

// itProxyLimiters are the images the test's proxy lets hold NET_ADMIN in an app's namespace (EXC-899).
var itProxyLimiters []string

type realRig struct {
	t                *testing.T
	direct           *client.Client
	rt               *Runtime
	db, edge, prefix string
	// tag makes this rig's project and app ids its own: the runtime finds both by label on the whole
	// Docker host, where a stopped or a parallel run has left or holds others.
	tag, project string
}

// appID is this rig's id for the app a test calls name.
func (r *realRig) appID(name string) string { return "app-" + name + "-" + r.tag }

func newRealRig(t *testing.T) *realRig {
	t.Helper()
	return newRealRigWith(t, nil)
}

// newRealRigWith lets a test change the runtime's options and what its database container runs.
func newRealRigWith(t *testing.T, configure func(*Options), dbCommand ...string) *realRig {
	t.Helper()
	takeTheHost(t)
	direct, err := client.NewClientWithOpts(client.FromEnv, client.WithAPIVersionNegotiation())
	if err != nil {
		t.Skipf("no engine: %v", err)
	}
	ctx := context.Background()
	if _, err := direct.Ping(ctx); err != nil {
		t.Skipf("no engine: %v", err)
	}
	tag := shortHash(t.Name()+time.Now().String(), 6)
	prefix := "excalibase-it" + tag
	rig := &realRig{t: t, direct: direct, prefix: prefix, db: prefix + "-postgres", edge: prefix + "-edge",
		tag: tag, project: "proj-it" + tag}
	pullDirect(t, direct, itBusybox)
	rig.run(rig.db, map[string]string{labelManaged: "true"}, dbCommand...)
	rig.run(rig.edge, nil)
	routes := t.TempDir()
	options := Options{
		NetworkPrefix: prefix + "-net-", VolumePrefix: prefix + "-vol-", EdgeContainer: rig.edge,
		EdgeTLSAddress: "127.0.0.1:1", RoutesDir: routes, ProbeBinary: buildProbe(t), ToolsImage: itBusybox,
		Route: apphost.Route{Domain: "apps.example.com", TLS: true}, Projects: fakeScopes{rig.db: rig.project},
		PollInterval: 200 * time.Millisecond, MinReady: time.Second,
	}
	if configure != nil {
		configure(&options)
	}
	proxied := proxyTo(t, engineproxy.Policy{
		ManagedLabel: labelManaged, NetworkPrefix: prefix + "-net-", VolumePrefix: prefix + "-vol-",
		ContainerPrefix: "excalibase-", EdgeContainer: rig.edge, LimiterImages: itProxyLimiters, AppDiskRoot: options.DiskRoot,
	})
	// Registered after the proxy, so it runs while the proxy still serves.
	t.Cleanup(rig.cleanup)
	var engine Engine = proxied
	if os.Getenv("IT_NO_CPU_LIMIT") != "" {
		engine = noCPULimit{Engine: proxied}
	}
	rig.rt, err = New(engine, options)
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.rt.VerifyEngine(ctx); err != nil {
		t.Fatal(err)
	}
	return rig
}

// noCPULimit drops CPU limits where the engine's user has no cpu cgroup controller (a
// desktop session delegates only memory and pids): IT_NO_CPU_LIMIT=1 runs the rest of the test there.
type noCPULimit struct{ Engine }

func (n noCPULimit) ContainerCreate(ctx context.Context, config *container.Config, host *container.HostConfig,
	networking *network.NetworkingConfig, platform *ocispec.Platform, name string) (container.CreateResponse, error) {
	unlimited := *host
	unlimited.NanoCPUs = 0
	return n.Engine.ContainerCreate(ctx, config, &unlimited, networking, platform, name)
}

func pullDirect(t *testing.T, engine *client.Client, ref string) {
	t.Helper()
	stream, err := engine.ImagePull(context.Background(), ref, image.PullOptions{})
	if err != nil {
		t.Fatalf("pull %s: %v", ref, err)
	}
	_, _ = io.Copy(io.Discard, stream)
	_ = stream.Close()
}

// run starts a long-lived busybox the test owns, standing in for a database or the edge.
func (r *realRig) run(name string, labels map[string]string, command ...string) {
	ctx := context.Background()
	if len(command) == 0 {
		command = []string{"sleep", "3600"}
	}
	created, err := r.direct.ContainerCreate(ctx, &container.Config{Image: itBusybox, Cmd: command, Labels: labels},
		&container.HostConfig{}, nil, nil, name)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := r.direct.ContainerStart(ctx, created.ID, container.StartOptions{}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *realRig) cleanup() {
	ctx := context.Background()
	if r.rt != nil {
		if err := r.rt.TeardownProject(ctx, r.project, r.db); err != nil {
			r.t.Errorf("teardown: %v", err)
		}
	}
	for _, name := range []string{r.db, r.edge} {
		_ = r.direct.ContainerRemove(ctx, name, container.RemoveOptions{Force: true})
	}
	// The shared probe volume is no project's, so a teardown leaves it; this rig made it.
	shared, _ := r.direct.VolumeList(ctx, volume.ListOptions{Filters: labelFilter(engineproxy.SharedReadOnlyLabel, "true")})
	for _, probe := range shared.Volumes {
		if strings.HasPrefix(probe.Name, r.prefix+"-vol-") {
			_ = r.direct.VolumeRemove(ctx, probe.Name, false)
		}
	}
}

func proxyTo(t *testing.T, policy engineproxy.Policy) *client.Client {
	t.Helper()
	socket := strings.TrimPrefix(client.DefaultDockerHost, "unix://")
	if host := os.Getenv("DOCKER_HOST"); strings.HasPrefix(host, "unix://") {
		socket = strings.TrimPrefix(host, "unix://")
	}
	dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, "unix", socket)
	}
	handler := engineproxy.NewHandler(policy, &url.URL{Scheme: "http", Host: "engine"}, &http.Transport{DialContext: dial})
	if policy.AppDiskRoot != "" {
		disks, err := engineproxy.OpenDiskDirs(policy.AppDiskRoot, engineproxy.RequireNoexecFile)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = disks.Close() })
		handler.WithDiskDirs(disks)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	proxied, err := client.NewClientWithOpts(client.WithHost("tcp://"+server.Listener.Addr().String()), client.WithAPIVersionNegotiation())
	if err != nil {
		t.Fatal(err)
	}
	return proxied
}

func buildProbe(t *testing.T) []byte {
	t.Helper()
	out := filepath.Join(t.TempDir(), "probe")
	build := exec.Command("go", "build", "-o", out, "../../cmd/app-probe")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build the probe: %v\n%s", err, output)
	}
	probe, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return probe
}

func (r *realRig) itApp(body string) *apphost.App {
	return &apphost.App{
		ID: r.appID("it"), ProjectID: r.project, Name: "web", Image: itBusybox, Port: 8080, Replicas: 1, Tier: domain.Free,
		Args: []string{"sh", "-c", "mkdir -p /tmp/www && echo " + body + " > /tmp/www/index.html && echo serving " + body +
			" && exec httpd -f -p 8080 -h /tmp/www"},
		HealthCheckPath: "/", Disk: &apphost.AppDisk{MountPath: "/data", Size: "1Gi"}, Status: apphost.StatusCreated,
	}
}

func (r *realRig) deploy(app *apphost.App, deployID string) {
	r.t.Helper()
	opts := RenderOptions("apps.example.com", "default")
	opts.DeployID, opts.EnvRevision = deployID, "1"
	workload, err := k8s.RenderAppWorkload(r.db, app, stubResolver{}, opts)
	if err != nil {
		r.t.Fatal(err)
	}
	ctx := context.Background()
	// As a deploy does: the proxy mounts only a disk that exists and is the app's (EXC-682).
	if err := r.rt.CreateAppDisk(ctx, r.db, app, "", k8s.DiskJobOptions{Timeout: time.Minute}); err != nil {
		r.t.Fatalf("disk for %s: %v", deployID, err)
	}
	if err := r.rt.ApplyAppWorkload(ctx, r.db, workload); err != nil {
		r.t.Fatalf("apply %s: %v", deployID, err)
	}
	if err := r.rt.WaitForAppRollout(ctx, r.db, k8s.AppObjectName(app.Name), deployID, 2*time.Minute); err != nil {
		r.t.Fatalf("rollout %s: %v", deployID, err)
	}
}

// fromEdge fetches the app the way the edge does: by container name on the project network.
func (r *realRig) fromEdge(target string) (string, error) {
	output, err := exec.Command("docker", "exec", r.edge, "wget", "-qO-", "-T", "3", "http://"+target+":8080/").CombinedOutput()
	return strings.TrimSpace(string(output)), err
}

func (r *realRig) serving() string {
	r.t.Helper()
	record, err := r.rt.loadRecord(r.project, r.appID("it"))
	if err != nil || record == nil || len(record.Serving) != 1 {
		r.t.Fatalf("record %+v (%v)", record, err)
	}
	return record.Serving[0]
}

func TestRealEngineRunsAnAppThroughTheProxy(t *testing.T) {
	rig := newRealRig(t)
	ctx := context.Background()
	if err := rig.rt.CreateAppDisk(ctx, rig.db, rig.itApp("one"), "", k8s.DiskJobOptions{Timeout: time.Minute}); err != nil {
		t.Fatal(err)
	}
	rig.deploy(rig.itApp("one"), "dep-1")
	if body, err := rig.fromEdge(rig.serving()); err != nil || body != "one" {
		t.Fatalf("v1 from the edge: %q (%v)", body, err)
	}
	rig.deploy(rig.itApp("two"), "dep-2")
	if body, err := rig.fromEdge(rig.serving()); err != nil || body != "two" {
		t.Fatalf("v2 from the edge: %q (%v)", body, err)
	}
	page, err := rig.rt.AppLogs(ctx, rig.db, rig.appID("it"), k8s.AppLogOptions{TailLines: 10})
	if err != nil || len(page.Lines) == 0 || !strings.Contains(page.Lines[0].Text, "serving two") {
		t.Fatalf("logs %+v (%v)", page.Lines, err)
	}
	if _, err := rig.rt.AppDiskUsage(ctx, rig.db, rig.appID("it"), *rig.itApp("x").Disk, k8s.DiskJobOptions{Timeout: time.Minute}); err != nil {
		t.Fatalf("disk usage: %v", err)
	}
	serving := rig.serving()
	if err := rig.rt.PauseAppWorkload(ctx, rig.db, rig.appID("it")); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.fromEdge(serving); err == nil {
		t.Fatal("a paused app answered")
	}
	if err := rig.rt.ResumeAppWorkload(ctx, rig.db, rig.appID("it"), "web", domain.Free, 2*time.Minute); err != nil {
		t.Fatal(err)
	}
	if body, err := rig.fromEdge(rig.serving()); err != nil || body != "two" {
		t.Fatalf("after resume: %q (%v)", body, err)
	}
	if err := rig.rt.DeleteAppWorkload(ctx, rig.db, rig.appID("it"), time.Minute); err != nil {
		t.Fatal(err)
	}
	list, err := rig.direct.ContainerList(ctx, container.ListOptions{All: true, Filters: labelFilter(labelApp, rig.appID("it"))})
	if err != nil || len(list) != 0 {
		t.Fatalf("containers left: %d (%v)", len(list), err)
	}
}

// EXC-669: on a real engine through the real proxy, one app reaches another
// by its bare name, and arguments read the app's variables as on Kubernetes.
func TestRealEngineAppsReachEachOtherByName(t *testing.T) {
	rig := newRealRig(t)
	ctx := context.Background()
	web := rig.itApp("unused")
	web.Disk = nil
	web.Args = []string{"sh", "-c", "mkdir -p /tmp/www && echo $(BODY) > /tmp/www/index.html && exec httpd -f -p 8080 -h /tmp/www"}
	web.Env = []apphost.EnvVar{{Name: "BODY", Kind: apphost.KindLiteral, Value: literal("expanded")}}
	rig.deploy(web, "dep-web")

	caller := rig.itApp("caller")
	caller.ID, caller.Name, caller.Disk = rig.appID("it2"), "caller", nil
	rig.deploy(caller, "dep-caller")
	list, err := rig.direct.ContainerList(ctx, container.ListOptions{Filters: labelFilter(labelApp, caller.ID)})
	if err != nil || len(list) != 1 {
		t.Fatalf("caller containers: %d (%v)", len(list), err)
	}
	output, err := exec.Command("docker", "exec", list[0].ID, "wget", "-qO-", "-T", "3", "http://web:8080/").CombinedOutput()
	if body := strings.TrimSpace(string(output)); err != nil || body != "expanded" {
		t.Fatalf("web by name from caller: %q (%v)", body, err)
	}
	for _, id := range []string{web.ID, caller.ID} {
		if err := rig.rt.DeleteAppWorkload(ctx, rig.db, id, time.Minute); err != nil {
			t.Fatal(err)
		}
	}
}

// Valkey starts as root and steps down to its own user (setpriv); without a
// sandbox that needs the step-down capabilities the runtime keeps (EXC-669).
func TestRealEngineAnUnsandboxedAppStepsDownFromRoot(t *testing.T) {
	rig := newRealRig(t)
	ctx := context.Background()
	cache := rig.itApp("unused")
	cache.Name, cache.Image, cache.Port, cache.HealthCheckPath = "valkey", itValkey, 0, ""
	cache.Internal = true
	cache.InternalPorts = []apphost.InternalPort{{Port: 6379, Protocol: apphost.ProtocolTCP}}
	cache.Args = []string{"--appendonly", "yes", "--dir", "/data"}
	rig.deploy(cache, "dep-valkey")
	list, err := rig.direct.ContainerList(ctx, container.ListOptions{Filters: labelFilter(labelApp, cache.ID)})
	if err != nil || len(list) != 1 {
		t.Fatalf("valkey containers: %d (%v)", len(list), err)
	}
	output, err := exec.Command("docker", "exec", list[0].ID, "valkey-cli", "ping").CombinedOutput()
	if reply := strings.TrimSpace(string(output)); err != nil || reply != "PONG" {
		t.Fatalf("valkey: %q (%v)", reply, err)
	}
	// A musl app on a network with no way out reaches its database by name (EXC-1224).
	if output, err := exec.Command("docker", "exec", list[0].ID, "getent", "hosts", rig.db).CombinedOutput(); err != nil {
		t.Fatalf("the database by name from a musl app: %q (%v)", output, err)
	}
	top, err := rig.direct.ContainerTop(ctx, list[0].ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	user, command := slices.Index(top.Titles, "UID"), slices.Index(top.Titles, "CMD")
	server := slices.IndexFunc(top.Processes, func(process []string) bool { return strings.Contains(process[command], "valkey-server") })
	if server < 0 || top.Processes[server][user] == "root" || top.Processes[server][user] == "0" {
		t.Fatalf("valkey runs as root or not at all: %v", top.Processes)
	}
	if err := rig.rt.DeleteAppWorkload(ctx, rig.db, cache.ID, time.Minute); err != nil {
		t.Fatal(err)
	}
}
