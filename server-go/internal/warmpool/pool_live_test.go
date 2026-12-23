//go:build live

package warmpool

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	corev1 "k8s.io/api/core/v1"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Run against a k3d cluster with CNPG installed (proof script in the EXC-994 PR):
//
//	WARMPOOL_ADMIN_KUBECONFIG=... WARMPOOL_POOL_KUBECONFIG=... WARMPOOL_PG_IMAGE=... \
//	  go test ./internal/warmpool/ -tags=live -run TestLiveWarmPool -v -timeout 30m
//
// The admin kubeconfig sets the database up; the pool runs as provisioning's
// service account with the chart's roles, flag on.

// clockLeases is the lease table's contract on a real clock.
type clockLeases struct {
	mu      sync.Mutex
	token   int64
	holder  string
	expires time.Time
}

func (c *clockLeases) AcquireWarmDiskLease(_ context.Context, _, holder string, ttl time.Duration) (int64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Now().Before(c.expires) {
		return 0, storage.ErrWarmDiskLeased
	}
	c.token++
	c.holder, c.expires = holder, time.Now().Add(ttl)
	return c.token, nil
}

func (c *clockLeases) live(holder string, token int64) bool {
	return token == c.token && time.Now().Before(c.expires) && (holder == "" || holder == c.holder)
}

func (c *clockLeases) RenewWarmDiskLease(_ context.Context, _, holder string, token int64, ttl time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.live(holder, token) {
		return storage.ErrWarmDiskLeaseLost
	}
	c.expires = time.Now().Add(ttl)
	return nil
}

func (c *clockLeases) ReleaseWarmDiskLease(_ context.Context, _, holder string, token int64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.live(holder, token) {
		return storage.ErrWarmDiskLeaseLost
	}
	c.expires = time.Now()
	return nil
}

func (c *clockLeases) CheckWarmDiskLease(_ context.Context, _ string, token int64) (time.Duration, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.live("", token) {
		return 0, storage.ErrWarmDiskLeaseLost
	}
	return time.Until(c.expires), nil
}

type liveWorld struct {
	admin, poolKube *k8s.Client
	pool            *Pool
	db              Database
	record          *memRecorder
	writer          *Writer
	inspector       *KubeDiskInspector
}

const liveNS = "proj-warmproof"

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

func newLiveWorld(t *testing.T) *liveWorld {
	t.Helper()
	w := &liveWorld{admin: liveClient(t, "WARMPOOL_ADMIN_KUBECONFIG"), poolKube: liveClient(t, "WARMPOOL_POOL_KUBECONFIG"), record: &memRecorder{}}
	w.db = Database{ProjectID: "warmproof", Namespace: liveNS, Cluster: "warmproof-postgres", Pod: "warmproof-postgres-1", Sold: Size{CPUMilli: 500, MemBytes: 512 << 20}}
	fence, err := NewFence(&clockLeases{}, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	pods := NewKubePods(w.poolKube.Clientset())
	w.writer, err = NewWriter(fence, w.poolKube, pods)
	if err != nil {
		t.Fatal(err)
	}
	steps, err := NewKubeSteps(w.writer, w.poolKube, pods, provisioner.NewPostgreSQLProvisioner(w.poolKube, ""))
	if err != nil {
		t.Fatal(err)
	}
	w.inspector = NewKubeDiskInspector(w.poolKube.Clientset())
	attacher, err := NewLocalDisk(w.inspector, fence)
	if err != nil {
		t.Fatal(err)
	}
	w.pool, err = NewPool(PoolConfig{Held: nothingHeld,
		Leases: fence, Attacher: attacher, Steps: steps, Record: w.record, Holder: "proof", Warm: Size{CPUMilli: 20, MemBytes: 128 << 20},
		Timeouts: Timeouts{Poll: 100 * time.Millisecond, Stop: 2 * time.Minute, Start: 5 * time.Minute, Resize: 2 * time.Minute, Ready: 2 * time.Minute},
		Active:   func(context.Context, string) (bool, error) { return true, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func (w *liveWorld) createDatabase(t *testing.T, ctx context.Context) {
	t.Helper()
	cluster := k8s.BuildPostgreSQLCluster(k8s.PostgreSQLClusterOpts{
		ProjectID: w.db.ProjectID, Infra: domain.NewInfraNames(w.db.ProjectID), Namespace: liveNS, Serverless: true,
		ImageName: os.Getenv("WARMPOOL_PG_IMAGE"), DatabaseName: "app", MasterUsername: "app",
		Tier: config.TierConfig{Instances: 1, StorageSize: "1Gi", CPU: "500m", Memory: "512Mi"},
	})
	if err := w.admin.ApplyCRD(ctx, k8s.CNPGClusterGVR, liveNS, cluster); err != nil {
		t.Fatalf("apply cluster: %v", err)
	}
	w.waitReady(t, ctx, 10*time.Minute)
}

func (w *liveWorld) waitReady(t *testing.T, ctx context.Context, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if ready, err := w.admin.IsPodReady(ctx, liveNS, w.db.Pod); err == nil && ready {
			return
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("%s never became ready", w.db.Pod)
}

func (w *liveWorld) psql(t *testing.T, ctx context.Context, sql string) string {
	t.Helper()
	out, err := w.admin.ExecInPod(ctx, liveNS, w.db.Pod, "postgres", []string{"psql", "-U", "postgres", "-d", "app", "-Atc", sql})
	if err != nil {
		t.Fatalf("psql %q: %v", sql, err)
	}
	return strings.TrimSpace(out)
}

func (w *liveWorld) pod(t *testing.T, ctx context.Context) *corev1.Pod {
	t.Helper()
	pod, err := w.admin.Clientset().CoreV1().Pods(liveNS).Get(ctx, w.db.Pod, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return pod
}

func (w *liveWorld) timed(t *testing.T, what string, run func() error) time.Duration {
	t.Helper()
	started := time.Now()
	if err := run(); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	took := time.Since(started)
	t.Logf("PROOF %s took %d ms", what, took.Milliseconds())
	return took
}

func TestLiveWarmPoolSleepWakeCycle(t *testing.T) {
	w := newLiveWorld(t)
	ctx := context.Background()
	w.createDatabase(t, ctx)
	claim, err := w.admin.Clientset().CoreV1().PersistentVolumeClaims(liveNS).Get(ctx, w.db.Pod, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("PROOF claim access modes %v", claim.Spec.AccessModes)
	if len(claim.Spec.AccessModes) != 1 || claim.Spec.AccessModes[0] != corev1.ReadWriteOncePod {
		t.Fatalf("the serverless claim is %v", claim.Spec.AccessModes)
	}
	w.psql(t, ctx, "create table proof(id serial primary key, at timestamptz default now()); insert into proof default values")
	uid := w.pod(t, ctx).UID

	w.timed(t, "sleep-warm (suspend backup, stop watchers, fence, postgres down, shrink, applied)", func() error { return w.pool.SleepWarm(ctx, w.db) })
	asleep := w.pod(t, ctx)
	t.Logf("PROOF asleep: phase=%s ready=%v allocated=%v", asleep.Status.Phase, podReady(asleep), asleep.Status.ContainerStatuses[0].Resources.Limits)
	if asleep.UID != uid || podReady(asleep) {
		t.Fatalf("asleep pod: uid %s ready %v", asleep.UID, podReady(asleep))
	}
	w.checkAsleepReads(t, ctx)
	w.checkStaleHolderIsRefused(t, ctx)

	for i := 1; i <= 5; i++ {
		w.timed(t, "wake from warm (attach, grow, applied, attach, stamp, unfence, ready)", func() error { return w.pool.Wake(ctx, w.db) })
		if got := w.psql(t, ctx, "insert into proof default values returning (select count(*) from proof)"); got == "" {
			t.Fatal("no row count")
		}
		woken := w.pod(t, ctx)
		limits := woken.Status.ContainerStatuses[0].Resources.Limits
		if woken.UID != uid || limits.Cpu().MilliValue() != 500 || limits.Memory().Value() != 512<<20 {
			t.Fatalf("woken pod: uid %s limits %v", woken.UID, limits)
		}
		// CNPG waits about 20 s after a wake before it will stop Postgres again (design, risk 3).
		time.Sleep(25 * time.Second)
		w.timed(t, "sleep-warm again", func() error { return w.pool.SleepWarm(ctx, w.db) })
	}

	w.timed(t, "cool (hibernate the fenced database)", func() error { return w.pool.Cool(ctx, w.db) })
	w.timed(t, "wake from cold (pod created fenced at full size, attach, unfence, ready)", func() error { return w.pool.Wake(ctx, w.db) })
	t.Logf("PROOF rows after the cycles: %s", w.psql(t, ctx, "select count(*) from proof"))
	time.Sleep(25 * time.Second)
	w.timed(t, "sleep-cold", func() error { return w.pool.SleepCold(ctx, w.db) })
	w.timed(t, "warm (planner path: cold to warm)", func() error { return w.pool.Warm(ctx, w.db) })
	w.timed(t, "wake after warm", func() error { return w.pool.Wake(ctx, w.db) })
	t.Logf("PROOF final rows %s, archive %s", w.psql(t, ctx, "select count(*) from proof"),
		w.psql(t, ctx, "select 'archive_mode='||current_setting('archive_mode')"))
	for _, record := range w.record.records {
		if record.Err != nil {
			t.Errorf("%s failed: %v", record.Action, record.Err)
		}
	}
	t.Logf("PROOF %d actions recorded", len(w.record.records))
}

func podReady(pod *corev1.Pod) bool {
	for _, condition := range pod.Status.Conditions {
		if condition.Type == corev1.PodReady {
			return condition.Status == corev1.ConditionTrue
		}
	}
	return false
}

// A fenced database reads as asleep through the platform's own status read.
func (w *liveWorld) checkAsleepReads(t *testing.T, ctx context.Context) {
	t.Helper()
	status, err := provisioner.NewPostgreSQLProvisioner(w.admin, "").GetStatus(ctx, liveNS, w.db.ProjectID)
	if err != nil || status.Phase != provisioner.PhaseAsleep {
		t.Fatalf("status %+v %v", status, err)
	}
	asleep, err := k8s.ClusterAsleepNamed(ctx, w.admin, liveNS, domain.NewInfraNames(w.db.ProjectID))
	if err != nil || !asleep {
		t.Fatalf("asleep %v %v", asleep, err)
	}
	t.Logf("PROOF status while fenced: phase=%s", status.Phase)
}

// The review's race, on a real API server: a holder whose lease was replaced
// still believes it holds the disk; Kubernetes refuses its writes because a
// later token is stamped on the Cluster and the pod.
func (w *liveWorld) checkStaleHolderIsRefused(t *testing.T, ctx context.Context) {
	t.Helper()
	// The sleep held token 1 and stamped it; a later holder stamps 2.
	stale := Lease{Disk: w.db.Disk(), Holder: "stalled", Token: 1}
	later := Lease{Disk: w.db.Disk(), Holder: "later", Token: 2}
	trusting := &Writer{guard: alwaysLive{}, clusters: w.writer.clusters, pods: w.writer.pods}
	if _, err := trusting.StampPod(ctx, later, w.db.Pod); err != nil {
		t.Fatalf("later holder stamp: %v", err)
	}
	if err := trusting.UpdateCluster(ctx, later, w.db.Cluster, func(*unstructured.Unstructured) error { return nil }); err != nil {
		t.Fatalf("later holder cluster stamp: %v", err)
	}
	_, err := trusting.ResizePod(ctx, stale, w.db.Pod, Size{CPUMilli: 10, MemBytes: 64 << 20})
	if !errors.Is(err, storage.ErrWarmDiskLeaseLost) {
		t.Fatalf("stale shrink on the real pod: %v", err)
	}
	err = trusting.UpdateCluster(ctx, stale, w.db.Cluster, func(*unstructured.Unstructured) error { return nil })
	if !errors.Is(err, storage.ErrWarmDiskLeaseLost) {
		t.Fatalf("stale cluster write: %v", err)
	}
	t.Log("PROOF a stale holder's shrink and cluster write were refused by the stamped token")
}

type alwaysLive struct{}

func (alwaysLive) Guard(context.Context, Lease) (time.Duration, error) { return 10 * time.Second, nil }
