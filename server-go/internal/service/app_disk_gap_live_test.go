//go:build live

package service

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	nodev1 "k8s.io/api/node/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

const (
	diskGapRuns     = 5
	diskGapSettle   = 6 * time.Second
	diskGapInterval = 25 * time.Millisecond
)

// EXC-917: the gap a deploy of an app with a disk leaves, measured with a request loop through the edge, with the
// prepared switch off and on. LIVE_KUBECONFIG points it at a cluster you made (k3d with a storage class of your own,
// LIVE_DISK_STORAGE_CLASS, and LIVE_DISK_RWOP=1 for ReadWriteOncePod claims); without it the usual k3s lab runs, on local-path.
//
// Run with: go test ./internal/service/ -tags=live -run TestLiveDiskDeployGap -v -count=1 -timeout 60m
func TestLiveDiskDeployGap(t *testing.T) {
	lab := startDiskGapLab(t)
	class := os.Getenv("LIVE_DISK_STORAGE_CLASS")
	if class == "" {
		class = "local-path"
	}
	rwop := os.Getenv("LIVE_DISK_RWOP") != ""
	t.Logf("storage class %s, ReadWriteOncePod %v", class, rwop)
	for _, prepared := range []bool{false, true} {
		name := map[bool]string{false: "off", true: "on"}[prepared]
		t.Run("prepared switch "+name, func(t *testing.T) {
			gaps := measureDiskGaps(t, lab, class, rwop, prepared)
			slices.Sort(gaps)
			t.Logf("RESULT storage=%s rwop=%v prepared=%s gaps(ms) sorted=%v p50=%d max=%d", class, rwop, name, gaps, gaps[len(gaps)/2], gaps[len(gaps)-1])
		})
	}
}

func measureDiskGaps(t *testing.T, lab *appLiveLab, class string, rwop, prepared bool) []int64 {
	t.Helper()
	project := fmt.Sprintf("proj-gap-%v", prepared)
	app := lab.app(t, project, "web", testimages.NginxUnprivileged127)
	app.Disk = &apphost.AppDisk{MountPath: "/data", Size: "1Gi"}
	svc, deploys, apps := lab.service(app)
	svc.render.DiskStorageClass = class
	orgs := fakestore.NewOrgs()
	orgs.AddOrg("org1", "FREE")
	free, _ := config.GetTierConfig("FREE")
	svc.SetDiskLimits(NewAppDiskLimits(NewOrgPlanTiers(lab.instances, orgs), fixedTierConfigs{"FREE": free}))
	svc.SetDiskJobs(k8s.DiskJobOptions{Image: tplLiveDiskTools, RuntimeClass: lab.runtimeClass, Timeout: 5 * time.Minute})
	enabled := []features.Feature{}
	if prepared {
		enabled = append(enabled, features.AppDiskPreparedSwitch)
	}
	if rwop {
		enabled = append(enabled, features.AppDiskRWOP)
	}
	svc.SetFeatureFlags(features.NewStatic(enabled...))

	first := lab.deploy(t, svc, app)
	lab.expectOutcome(t, deploys, first.ID, apphost.DeployStatusSucceeded, apphost.StatusRunning)
	probe := newEdgeProbe(t, lab, app)
	eventuallyLive(t, "v1 answers through the edge", 3*time.Minute, func() bool { return probe.get().version == blueGreenV1 })

	images := []string{testimages.NginxUnprivileged128, testimages.NginxUnprivileged127}
	var gaps []int64
	for run := 0; run < diskGapRuns; run++ {
		apps.mu.Lock()
		apps.apps[app.ProjectID+"/"+app.ID].Image = images[run%2]
		apps.mu.Unlock()
		load := startGapLoad(probe)
		time.Sleep(2 * time.Second)
		deploy := lab.deploy(t, svc, app)
		lab.expectOutcome(t, deploys, deploy.ID, apphost.DeployStatusSucceeded, apphost.StatusRunning)
		time.Sleep(diskGapSettle)
		gap, failed, total := load.stop()
		t.Logf("run %d: gap %d ms, %d of %d requests failed", run+1, gap.Milliseconds(), failed, total)
		gaps = append(gaps, gap.Milliseconds())
	}
	return gaps
}

// gapLoad sends a request every diskGapInterval and keeps when the failures started and ended.
type gapLoad struct {
	done           chan struct{}
	wg             sync.WaitGroup
	mu             sync.Mutex
	total, failed  int
	firstFail, end time.Time
}

func startGapLoad(p *edgeProbe) *gapLoad {
	load := &gapLoad{done: make(chan struct{})}
	ticker := time.NewTicker(diskGapInterval)
	load.wg.Add(1)
	go func() {
		defer load.wg.Done()
		defer ticker.Stop()
		for {
			select {
			case <-load.done:
				return
			case at := <-ticker.C:
				load.wg.Add(1)
				go func() {
					defer load.wg.Done()
					load.record(at, p.get().err != nil)
				}()
			}
		}
	}()
	return load
}

// record counts one request sent at the given time.
func (l *gapLoad) record(at time.Time, failed bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.total++
	if !failed {
		return
	}
	l.failed++
	if l.firstFail.IsZero() || at.Before(l.firstFail) {
		l.firstFail = at
	}
	if at.After(l.end) {
		l.end = at
	}
}

// stop is the gap: from the first failed request to the last one, plus one interval; zero when none failed.
func (l *gapLoad) stop() (time.Duration, int, int) {
	close(l.done)
	l.wg.Wait()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.failed == 0 {
		return 0, 0, l.total
	}
	return l.end.Sub(l.firstFail) + diskGapInterval, l.failed, l.total
}

// startDiskGapLab is the usual lab, or the cluster LIVE_KUBECONFIG names with only the edge installed on it.
func startDiskGapLab(t *testing.T) *appLiveLab {
	path := os.Getenv("LIVE_KUBECONFIG")
	if path == "" {
		return startAppLiveLab(t)
	}
	t.Helper()
	lab := &appLiveLab{ctx: context.Background(), runtimeClass: appLiveRuntimeClass, instances: fakestore.NewInstances()}
	t.Setenv("KUBECONFIG", path)
	var err error
	if lab.client, err = k8s.NewClientWith(k8s.ClientOptions{KubeconfigPath: path}); err != nil {
		t.Fatalf("client: %v", err)
	}
	raw, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		t.Fatal(err)
	}
	restConfig, err := clientcmd.RESTConfigFromKubeConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	if lab.cs, err = kubernetes.NewForConfig(restConfig); err != nil {
		t.Fatal(err)
	}
	nodes, err := lab.cs.CoreV1().Nodes().List(lab.ctx, metav1.ListOptions{})
	if err != nil || len(nodes.Items) == 0 {
		t.Fatalf("nodes: %v", err)
	}
	for _, address := range nodes.Items[0].Status.Addresses {
		if address.Type == corev1.NodeInternalIP {
			lab.nodeIP = address.Address
		}
	}
	lab.installHAProxy(t)
	class := &nodev1.RuntimeClass{ObjectMeta: metav1.ObjectMeta{Name: appLiveRuntimeClass}, Handler: "runc"}
	if _, err := lab.cs.NodeV1().RuntimeClasses().Create(lab.ctx, class, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatalf("create runtime class: %v", err)
	}
	return lab
}
