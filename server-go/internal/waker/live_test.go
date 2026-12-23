//go:build live

package waker_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	stdslices "slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/wakerapi"
	"github.com/excalibase/provisioning-poc/internal/warmpool"
)

// Run against a k3d cluster with CNPG (proof script in the EXC-995 PR):
//
//	WAKER_ADMIN_KUBECONFIG=... WAKER_POOL_KUBECONFIG=... WAKER_PG_IMAGE=... WAKER_IMAGE=... \
//	WAKER_LISTEN=0.0.0.0:24095 WAKER_CONTROL_PLANE_URL=http://host.k3d.internal:24095 \
//	  go test ./internal/waker/ -tags=live -run TestLiveWaker -v -timeout 40m
//
// The control plane's pool, sleep loop, wake service and waker API run here as
// provisioning's service account with the chart's roles; the waker runs as a pod
// with its projected token; a client pod connects to the public Service.

const (
	liveNS       = "proj-wakeproof"
	platformNS   = "excalibase"
	liveProject  = "wakeproof"
	livePort     = 30111
	liveService  = "wakeproof-postgres-public"
	liveCluster  = "wakeproof-postgres"
	livePod      = "wakeproof-postgres-1"
	wakerPodName = "excalibase-waker"
)

type liveRig struct {
	admin, pool *k8s.Client
	routes      *memRoutes
	poolSteps   *warmpool.Pool
	sleep       *warmpool.SleepLoop
	// extra adds routes to the control plane's API before it serves; plaintext lets a login skip TLS.
	extra     func(chi.Router, *warmpool.WakeService)
	wake      *warmpool.WakeService
	plaintext bool
	// queryStats loads pg_stat_statements, which the idle check reads (every project database has it, EXC-654).
	queryStats bool
	// wakeLog is what the control plane's wake route did, in order.
	wakeLog  []string
	db       warmpool.Database
	password string
}

func liveClient(t *testing.T, env string) *k8s.Client {
	t.Helper()
	path := os.Getenv(env)
	if path == "" {
		t.Skipf("%s is not set", env)
	}
	client, err := k8s.NewClientWith(k8s.ClientOptions{KubeconfigPath: path})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestLiveWakerSleepsAndWakesThroughThePublicPort(t *testing.T) {
	rig := &liveRig{admin: liveClient(t, "WAKER_ADMIN_KUBECONFIG"), pool: liveClient(t, "WAKER_POOL_KUBECONFIG"), routes: newMemRoutes()}
	ctx := context.Background()
	rig.createDatabase(t, ctx)
	rig.buildControlPlane(t, ctx)
	rig.startWakerPod(t, ctx)
	rig.startClientPod(t, ctx)
	rig.psqlAdmin(t, ctx, "CREATE TABLE t(id int); INSERT INTO t SELECT generate_series(1, 1000)")

	direct := rig.clientQuery(t, ctx, "select count(*) from t")
	t.Logf("PROOF awake query through the public port: %d ms, %s", direct.ms, direct.out)

	for round := 1; round <= 3; round++ {
		rig.sleepWhenIdle(t, ctx)
		woke := rig.clientQueries(t, ctx, 3)
		t.Logf("PROOF round %d warm wake, 3 clients at once: %v ms", round, woke)
		rig.afterWake(t, ctx)
	}

	rig.sleepWhenIdle(t, ctx)
	cool := time.Now()
	if err := rig.poolSteps.Cool(ctx, rig.db); err != nil {
		t.Fatalf("cool: %v", err)
	}
	t.Logf("PROOF cool took %d ms", time.Since(cool).Milliseconds())
	cold := rig.clientQuery(t, ctx, "select count(*) from t")
	t.Logf("PROOF cold wake through the public port: %d ms, %s", cold.ms, cold.out)
	rig.afterWake(t, ctx)
}

func (r *liveRig) createDatabase(t *testing.T, ctx context.Context) {
	t.Helper()
	cluster := k8s.BuildPostgreSQLCluster(k8s.PostgreSQLClusterOpts{
		ProjectID: liveProject, Infra: domain.NewInfraNames(liveProject), Namespace: liveNS, Serverless: true,
		ImageName: os.Getenv("WAKER_PG_IMAGE"), DatabaseName: "app", MasterUsername: "app", AllowPlaintext: r.plaintext, QueryStats: r.queryStats,
		Tier: config.TierConfig{Instances: 1, StorageSize: "1Gi", CPU: "500m", Memory: "512Mi"},
	})
	if err := r.admin.ApplyCRD(ctx, k8s.CNPGClusterGVR, liveNS, cluster); err != nil {
		t.Fatalf("apply cluster: %v", err)
	}
	waitFor(t, 10*time.Minute, "the database is ready", func() bool {
		ready, err := r.admin.IsPodReady(ctx, liveNS, livePod)
		return err == nil && ready
	})
	secret, err := r.admin.Clientset().CoreV1().Secrets(liveNS).Get(ctx, liveCluster+"-app", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	r.password = string(secret.Data["password"])
	err = r.pool.EnsurePublicDBService(ctx, liveNS, k8s.PublicDBServiceSpec{
		Name: liveService, Port: livePort, ReadWriteService: liveCluster + "-rw", SharedIPKey: "proof", ProjectID: liveProject,
	})
	if err != nil {
		t.Fatalf("public service: %v", err)
	}
	r.db = warmpool.Database{ProjectID: liveProject, Namespace: liveNS, Cluster: liveCluster, Pod: livePod, Sold: warmpool.Size{CPUMilli: 500, MemBytes: 512 << 20}}
}

func (r *liveRig) buildControlPlane(t *testing.T, ctx context.Context) {
	t.Helper()
	fence, err := warmpool.NewFence(&clockLeases{}, 30*time.Second)
	must(t, err)
	pods := warmpool.NewKubePods(r.pool.Clientset())
	writer, err := warmpool.NewWriter(fence, r.pool, pods)
	must(t, err)
	steps, err := warmpool.NewKubeSteps(writer, r.pool, pods, provisioner.NewPostgreSQLProvisioner(r.pool, ""))
	must(t, err)
	inspector := warmpool.NewKubeDiskInspector(r.pool.Clientset())
	attacher, err := warmpool.NewLocalDisk(inspector, fence)
	must(t, err)
	room, err := warmpool.NewRoom(r.pool, inspector, 15)
	must(t, err)
	r.poolSteps, err = warmpool.NewPool(warmpool.PoolConfig{
		Held:   nothingHeld,
		Leases: fence, Attacher: attacher, Steps: steps, Record: noRecord{}, Holder: "proof",
		Warm: warmpool.Size{CPUMilli: 20, MemBytes: 128 << 20}, Room: room,
		Timeouts:  warmpool.Timeouts{Poll: 100 * time.Millisecond, Stop: 2 * time.Minute, Start: 5 * time.Minute, Resize: 2 * time.Minute, Ready: 2 * time.Minute},
		Active:    func(context.Context, string) (bool, error) { return true, nil },
		AfterWake: afterWakeTakes(os.Getenv("WAKER_AFTERWAKE_DELAY")),
	})
	must(t, err)
	source, err := warmpool.NewKubeServerless(func(context.Context) (warmpool.ServerlessProjects, error) {
		active := []warmpool.ServerlessProject{{ProjectID: liveProject, Namespace: liveNS, Cluster: liveCluster, PublicService: liveService}}
		return warmpool.ServerlessProjects{Active: active}, nil
	}, r.pool, r.pool)
	must(t, err)
	r.sleep, err = warmpool.NewSleepLoop(warmpool.SleepLoopConfig{
		Held:   nothingHeld,
		Source: source, Activity: warmpool.NewKubeActivity(r.pool), Tracker: warmpool.NewIdleTracker(), Pool: r.poolSteps,
		Routes: r.routes, Public: r.pool, Clusters: r.pool, Disks: inspector, Leader: leading{},
		IdleAfter: 15 * time.Second, ListenWait: 15 * time.Second, ListenPoll: 100 * time.Millisecond,
	})
	must(t, err)
	wake, err := warmpool.NewWakeService(r.routes, r.pool, pods, r.pool, r.poolSteps)
	must(t, err)
	r.wake = wake
	tokens := k8s.NewWakerTokens(r.pool.Clientset(), platformNS, wakerPodName, wakerapi.Audience, 30*time.Second)
	// Off the cluster, the waker's calls arrive from the node's address, not its pod's.
	waker, err := handler.NewWakerHandler(tokens, podAddressed{memRoutes: r.routes, admin: r.admin}, wake)
	must(t, err)
	router := chi.NewRouter()
	waker.Mount(router)
	if r.extra != nil {
		r.extra(router, wake)
	}
	listener, err := net.Listen("tcp", os.Getenv("WAKER_LISTEN"))
	must(t, err)
	server := &http.Server{Handler: router, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
}

func (r *liveRig) startWakerPod(t *testing.T, ctx context.Context) {
	t.Helper()
	expiry := int64(3600)
	falseValue, trueValue, user := false, true, int64(1000)
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: wakerPodName, Namespace: platformNS, Labels: map[string]string{"app": "excalibase-waker"}},
		Spec: corev1.PodSpec{
			ServiceAccountName: wakerPodName, AutomountServiceAccountToken: &falseValue,
			SecurityContext: &corev1.PodSecurityContext{RunAsNonRoot: &trueValue, RunAsUser: &user},
			Containers: []corev1.Container{{
				Name: "waker", Image: os.Getenv("WAKER_IMAGE"), ImagePullPolicy: corev1.PullNever, Command: []string{"/bin/excalibase-waker"},
				Env:          []corev1.EnvVar{{Name: "CONTROL_PLANE_URL", Value: os.Getenv("WAKER_CONTROL_PLANE_URL")}},
				VolumeMounts: []corev1.VolumeMount{{Name: "token", MountPath: "/var/run/secrets/excalibase-waker", ReadOnly: true}},
			}},
			Volumes: []corev1.Volume{{Name: "token", VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
				Sources: []corev1.VolumeProjection{{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{
					Audience: wakerapi.Audience, ExpirationSeconds: &expiry, Path: "token",
				}}},
			}}}},
		},
	}
	if _, err := r.admin.Clientset().CoreV1().Pods(platformNS).Create(ctx, pod, metav1.CreateOptions{}); err != nil {
		t.Fatalf("waker pod: %v", err)
	}
	waitFor(t, 3*time.Minute, "the waker runs", func() bool {
		ready, err := r.admin.IsPodReady(ctx, platformNS, wakerPodName)
		return err == nil && ready
	})
}

func (r *liveRig) startClientPod(t *testing.T, ctx context.Context) {
	t.Helper()
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "client", Namespace: liveNS},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{
			Name: "client", Image: os.Getenv("WAKER_PG_IMAGE"), Command: []string{"sleep", "infinity"},
		}}},
	}
	if _, err := r.admin.Clientset().CoreV1().Pods(liveNS).Create(ctx, pod, metav1.CreateOptions{}); err != nil {
		t.Fatalf("client pod: %v", err)
	}
	waitFor(t, 5*time.Minute, "the client runs", func() bool {
		ready, err := r.admin.IsPodReady(ctx, liveNS, "client")
		return err == nil && ready
	})
}

func (r *liveRig) psqlAdmin(t *testing.T, ctx context.Context, sql string) {
	t.Helper()
	if _, err := r.admin.ExecInPod(ctx, liveNS, livePod, "postgres", []string{"psql", "-U", "postgres", "-d", "app", "-v", "ON_ERROR_STOP=1", "-c", sql}); err != nil {
		t.Fatalf("psql: %v", err)
	}
	if _, err := r.admin.ExecInPod(ctx, liveNS, livePod, "postgres", []string{"psql", "-U", "postgres", "-d", "app", "-c", "GRANT SELECT ON t TO app"}); err != nil {
		t.Fatalf("grant: %v", err)
	}
}

type queryResult struct {
	ms  int64
	out string
}

// query runs one query from the client pod through the public Service, timed
// inside the pod from before connecting to after the answer.
func (r *liveRig) query(ctx context.Context, sql string) (queryResult, error) {
	script := fmt.Sprintf(`s=$(date +%%s%%N); out=$(PGPASSWORD=%q PGCONNECT_TIMEOUT=120 psql "host=%s.%s.svc port=%d user=app dbname=app sslmode=require" -Atc %q) || exit 1; e=$(date +%%s%%N); echo "$(( (e - s) / 1000000 )) $out"`,
		r.password, liveService, liveNS, livePort, sql)
	out, err := r.admin.ExecInPod(ctx, liveNS, "client", "client", []string{"sh", "-c", script})
	if err != nil {
		return queryResult{}, fmt.Errorf("client query: %w: %s", err, out)
	}
	ms, answer, _ := strings.Cut(strings.TrimSpace(out), " ")
	took, err := strconv.ParseInt(ms, 10, 64)
	if err != nil {
		return queryResult{}, fmt.Errorf("client output %q", out)
	}
	if answer != "1000" {
		return queryResult{}, fmt.Errorf("the client read %q, not the 1000 rows", answer)
	}
	return queryResult{ms: took, out: answer}, nil
}

func (r *liveRig) clientQuery(t *testing.T, ctx context.Context, sql string) queryResult {
	t.Helper()
	result, err := r.query(ctx, sql)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func (r *liveRig) clientQueries(t *testing.T, ctx context.Context, clients int) []int64 {
	t.Helper()
	var wg sync.WaitGroup
	took := make([]int64, clients)
	errs := make([]error, clients)
	for i := range clients {
		wg.Add(1)
		go func() {
			defer wg.Done()
			result, err := r.query(ctx, "select count(*) from t")
			took[i], errs[i] = result.ms, err
		}()
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	return took
}

// sleepWhenIdle runs the leader's pass until the idle database is asleep behind the waker.
func (r *liveRig) sleepWhenIdle(t *testing.T, ctx context.Context) {
	t.Helper()
	started := time.Now()
	for time.Since(started) < 3*time.Minute {
		report := r.sleep.Pass(ctx)
		for _, err := range report.Failed {
			t.Logf("pass: %v", err)
		}
		if len(report.Slept) == 1 {
			route, err := r.routes.WakerRouteOf(ctx, liveProject)
			if err != nil || route.State != storage.WakerRouteAsleep {
				t.Fatalf("asleep without its route: %+v, %v", route, err)
			}
			t.Logf("PROOF idle %v, then asleep behind the waker at %s", time.Since(started).Round(time.Second), route.WakerAddress)
			r.expectOnWaker(t, ctx, route.WakerAddress)
			return
		}
		time.Sleep(5 * time.Second)
	}
	t.Fatal("the idle database never slept")
}

// expectOnWaker: the public Service answers through the waker's endpoint only;
// a database endpoint left beside it would take a share of the clients.
func (r *liveRig) expectOnWaker(t *testing.T, ctx context.Context, wakerAddress string) {
	t.Helper()
	svc, err := r.admin.Clientset().CoreV1().Services(liveNS).Get(ctx, liveService, metav1.GetOptions{})
	must(t, err)
	slices, err := r.admin.Clientset().DiscoveryV1().EndpointSlices(liveNS).List(ctx, metav1.ListOptions{LabelSelector: "kubernetes.io/service-name=" + liveService})
	must(t, err)
	var endpoints []string
	for _, slice := range slices.Items {
		for _, endpoint := range slice.Endpoints {
			endpoints = append(endpoints, slice.Name+"="+strings.Join(endpoint.Addresses, ","))
		}
	}
	onWaker := []string{k8s.WakerSliceName(liveService) + "=" + wakerAddress}
	if svc.Spec.Selector["excalibase.io/waker-hold"] != "true" || len(svc.Spec.Selector) != 1 || svc.Annotations[k8s.WakerRoutedAnnotation] == "" || !stdslices.Equal(endpoints, onWaker) {
		t.Fatalf("the Service is not on the waker alone: selector %v, annotations %v, endpoints %v", svc.Spec.Selector, svc.Annotations, endpoints)
	}
	t.Logf("PROOF the public Service has a selector no pod carries and answers from %v", endpoints)
}

// afterWake: the port is the database's again, and the next pass drops the route.
func (r *liveRig) afterWake(t *testing.T, ctx context.Context) {
	t.Helper()
	public, err := r.pool.PublicDBServiceRoute(ctx, liveNS, liveService)
	if err != nil || public.WakerNode != "" {
		t.Fatalf("the port is still on the waker: %+v, %v", public, err)
	}
	again := r.clientQuery(t, ctx, "select count(*) from t")
	t.Logf("PROOF next query, straight to the database: %d ms", again.ms)
	r.sleep.Pass(ctx)
	if _, err := r.routes.WakerRouteOf(ctx, liveProject); !errors.Is(err, storage.ErrNoWakerRoute) {
		t.Fatalf("the route outlived the wake: %v", err)
	}
}

func waitFor(t *testing.T, timeout time.Duration, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if done() {
			return
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("timed out waiting until %s", what)
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type leading struct{}

func (leading) IsLeader(context.Context) (bool, error) { return true, nil }

type noRecord struct{}

func (noRecord) Step(context.Context, warmpool.StepRecord) {}

// podAddressed records the waker's pod address in place of the connection's,
// which off the cluster is the node's.
type podAddressed struct {
	*memRoutes
	admin *k8s.Client
}

func (p podAddressed) MarkWakerListening(ctx context.Context, node, _ string, ports []int) error {
	pod, err := p.admin.Clientset().CoreV1().Pods(platformNS).Get(ctx, wakerPodName, metav1.GetOptions{})
	if err != nil {
		return err
	}
	return p.memRoutes.MarkWakerListening(ctx, node, pod.Status.PodIP, ports)
}

// clockLeases is the lease table on a real clock.
type clockLeases struct {
	mu      sync.Mutex
	token   int64
	expires time.Time
}

func (c *clockLeases) AcquireWarmDiskLease(_ context.Context, _, _ string, ttl time.Duration) (int64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Now().Before(c.expires) {
		return 0, storage.ErrWarmDiskLeased
	}
	c.token++
	c.expires = time.Now().Add(ttl)
	return c.token, nil
}

func (c *clockLeases) RenewWarmDiskLease(_ context.Context, _, _ string, token int64, ttl time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if token != c.token || !time.Now().Before(c.expires) {
		return storage.ErrWarmDiskLeaseLost
	}
	c.expires = time.Now().Add(ttl)
	return nil
}

func (c *clockLeases) ReleaseWarmDiskLease(_ context.Context, _, _ string, token int64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if token != c.token {
		return storage.ErrWarmDiskLeaseLost
	}
	c.expires = time.Now()
	return nil
}

func (c *clockLeases) CheckWarmDiskLease(_ context.Context, _ string, token int64) (time.Duration, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if token != c.token || !time.Now().Before(c.expires) {
		return 0, storage.ErrWarmDiskLeaseLost
	}
	return time.Until(c.expires), nil
}

// memRoutes is the route table in memory, with the store's state rules.
type memRoutes struct {
	mu     sync.Mutex
	routes map[string]storage.WakerRoute
}

func newMemRoutes() *memRoutes { return &memRoutes{routes: map[string]storage.WakerRoute{}} }

func (m *memRoutes) PutWakerRoute(_ context.Context, route storage.WakerRoute) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	route.State, route.StateAt = storage.WakerRouteSleeping, time.Now()
	m.routes[route.ProjectID] = route
	return nil
}

func (m *memRoutes) WakerRoutes(_ context.Context) ([]storage.WakerRoute, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	routes := make([]storage.WakerRoute, 0, len(m.routes))
	for _, route := range m.routes {
		routes = append(routes, route)
	}
	return routes, nil
}

func (m *memRoutes) WakerRoutesOn(_ context.Context, node string) ([]storage.WakerRoute, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var routes []storage.WakerRoute
	for _, route := range m.routes {
		if route.Node == node {
			routes = append(routes, route)
		}
	}
	return routes, nil
}

func (m *memRoutes) MarkWakerListening(_ context.Context, node, address string, ports []int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	for id, route := range m.routes {
		for _, port := range ports {
			if route.Node == node && route.Port == port {
				route.WakerAddress, route.ListeningAt = address, &now
				m.routes[id] = route
			}
		}
	}
	return nil
}

func (m *memRoutes) find(match func(storage.WakerRoute) bool) (storage.WakerRoute, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, route := range m.routes {
		if match(route) {
			return route, nil
		}
	}
	return storage.WakerRoute{}, storage.ErrNoWakerRoute
}

func (m *memRoutes) WakerRouteAt(_ context.Context, node string, port int) (storage.WakerRoute, error) {
	return m.find(func(route storage.WakerRoute) bool { return route.Node == node && route.Port == port })
}

func (m *memRoutes) WakerRouteOf(_ context.Context, projectID string) (storage.WakerRoute, error) {
	return m.find(func(route storage.WakerRoute) bool { return route.ProjectID == projectID })
}

func (m *memRoutes) move(projectID string, to storage.WakerRouteState, address string, from ...storage.WakerRouteState) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	route, ok := m.routes[projectID]
	if !ok {
		return storage.ErrNoWakerRoute
	}
	for _, state := range from {
		if route.State == state {
			route.State, route.StateAt = to, time.Now()
			if address != "" {
				route.DatabaseAddress = address
			}
			m.routes[projectID] = route
			return nil
		}
	}
	return storage.ErrNoWakerRoute
}

func (m *memRoutes) MarkWakerRouteAsleep(_ context.Context, projectID string) error {
	return m.move(projectID, storage.WakerRouteAsleep, "", storage.WakerRouteSleeping)
}

func (m *memRoutes) MarkWakerRouteAwake(_ context.Context, projectID, address string) error {
	return m.move(projectID, storage.WakerRouteAwake, address, storage.WakerRouteAsleep, storage.WakerRouteAwake)
}

func (m *memRoutes) DeleteWakerRoute(_ context.Context, projectID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.routes, projectID)
	return nil
}

// afterWakeTakes stands in for the watcher restart, which is a Helm install that waits for the watcher pod (14 s on
// staging); the rig has no watchers, so WAKER_AFTERWAKE_DELAY gives it that duration. Empty is instant.
func afterWakeTakes(delay string) func(context.Context, warmpool.Database) error {
	d, _ := time.ParseDuration(delay)
	return func(ctx context.Context, _ warmpool.Database) error {
		select {
		case <-time.After(d):
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func nothingHeld(context.Context, string) (bool, error) { return false, nil }
