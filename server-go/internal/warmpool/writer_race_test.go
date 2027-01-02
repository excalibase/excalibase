package warmpool

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/excalibase/provisioning-poc/internal/storage"
	"k8s.io/apimachinery/pkg/watch"
)

func laterLease() Lease {
	lease := testLease()
	lease.Holder = "pause"
	lease.Token++
	return lease
}

func setHibernationOn(cluster *unstructured.Unstructured) error {
	cluster.SetAnnotations(withAnnotation(cluster.GetAnnotations(), hibernationAnnotation, "on"))
	return nil
}

// assertNoStaleWriteAfter fails when the pod accepted a write from stale after
// a write from a later token.
func assertNoStaleWriteAfter(t *testing.T, tokens []string, stale Lease) {
	t.Helper()
	later := slices.IndexFunc(tokens, func(token string) bool { return token != "" && token != strconv.FormatInt(stale.Token, 10) })
	if later >= 0 && slices.Contains(tokens[later:], strconv.FormatInt(stale.Token, 10)) {
		t.Fatalf("the stale holder wrote the pod after a later holder: %v", tokens)
	}
}

// The review's race (PR 1001, round 3): a stale holder has checked the Cluster
// and is about to write the pod when a later holder writes only the Cluster (a
// user's pause). The later holder's Cluster write stamps the pod first, so the
// stale write conflicts and its re-read sees the later token.
func TestWriterRefusesAStalePodWriteAfterALaterHolderWroteOnlyTheCluster(t *testing.T) {
	for name, podToken := range map[string]int64{"stamped pod": testLease().Token, "recreated pod": 0} {
		t.Run(name, func(t *testing.T) {
			clusters := newRVClusters(testLease().Token)
			pods := newRVPods(podToken)
			stale := newTestWriter(t, &budgetGuard{budget: 5 * time.Second}, clusters, pods)
			later := newTestWriter(t, &budgetGuard{budget: 5 * time.Second}, clusters, pods)
			clusters.afterGet = func() {
				if err := later.UpdateCluster(context.Background(), laterLease(), testCluster, setHibernationOn); err != nil {
					t.Errorf("later holder: %v", err)
				}
			}
			_, err := stale.ResizePod(context.Background(), testLease(), testPod, warmSize)
			if !errors.Is(err, storage.ErrWarmDiskLeaseLost) {
				t.Fatalf("got %v", err)
			}
			if pods.resizes != 0 || pods.pod.Spec.Containers[0].Resources.Limits.Memory().Value() != 512*mib {
				t.Fatal("the stale resize landed")
			}
			assertNoStaleWriteAfter(t, pods.tokens, testLease())
		})
	}
}

// A stale holder that starts while a later holder's Cluster write is under way
// is refused: the later holder claims the Cluster before it lists the pods, so
// a pod it did not list still meets the later token on the Cluster.
func TestWriterRefusesAStaleHolderThatStartsDuringALaterClusterWrite(t *testing.T) {
	clusters := newRVClusters(testLease().Token)
	pods := newRVPods(0)
	stale := newTestWriter(t, &budgetGuard{budget: 5 * time.Second}, clusters, pods)
	later := newTestWriter(t, &budgetGuard{budget: 5 * time.Second}, clusters, pods)
	var staleErr error
	pods.afterList = func() { _, staleErr = stale.ResizePod(context.Background(), testLease(), testPod, warmSize) }
	if err := later.UpdateCluster(context.Background(), laterLease(), testCluster, setHibernationOn); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(staleErr, storage.ErrWarmDiskLeaseLost) || pods.resizes != 0 {
		t.Fatalf("stale holder: %v, %d resizes", staleErr, pods.resizes)
	}
}

// A Cluster write stamps the Cluster's pods before it changes the Cluster.
func TestWriterStampsTheClustersPodsBeforeItsChange(t *testing.T) {
	clusters := newRVClusters(0)
	pods := newRVPods(0)
	pods.beforeWrite = func(*rvPods) {
		if _, hibernated := clusters.obj.GetAnnotations()[hibernationAnnotation]; hibernated {
			t.Error("the pod was stamped after the Cluster changed")
		}
	}
	writer := newTestWriter(t, &budgetGuard{budget: 5 * time.Second}, clusters, pods)
	if err := writer.UpdateCluster(context.Background(), testLease(), testCluster, setHibernationOn); err != nil {
		t.Fatal(err)
	}
	if storedToken(t, pods.pod.Annotations) != testLease().Token || clusters.obj.GetAnnotations()[hibernationAnnotation] != "on" {
		t.Fatalf("pod %v, cluster %v", pods.pod.Annotations, clusters.obj.GetAnnotations())
	}
}

// A pod the writer cannot stamp leaves the Cluster unchanged: the error is honest.
func TestWriterLeavesTheClusterWhenItCannotStampAPod(t *testing.T) {
	clusters := newRVClusters(0)
	pods := newRVPods(0)
	pods.updateFailed = errors.New("api down")
	writer := newTestWriter(t, &budgetGuard{budget: 5 * time.Second}, clusters, pods)
	if err := writer.UpdateCluster(context.Background(), testLease(), testCluster, setHibernationOn); err == nil {
		t.Fatal("a failed pod stamp passed")
	}
	if _, hibernated := clusters.obj.GetAnnotations()[hibernationAnnotation]; hibernated {
		t.Fatal("the Cluster changed though its pod was not stamped")
	}
}

// A pod deleted between the list and the stamp has nothing left to protect.
func TestWriterSkipsAPodThatIsGone(t *testing.T) {
	clusters := newRVClusters(0)
	pods := newRVPods(0)
	pods.gone = true
	writer := newTestWriter(t, &budgetGuard{budget: 5 * time.Second}, clusters, pods)
	if err := writer.UpdateCluster(context.Background(), testLease(), testCluster, setHibernationOn); err != nil {
		t.Fatal(err)
	}
	if clusters.obj.GetAnnotations()[hibernationAnnotation] != "on" {
		t.Fatal("the Cluster was not changed")
	}
}

// lockedClusters and lockedPods share the rv fakes between goroutines.
type lockedClusters struct {
	mu    *sync.Mutex
	inner *rvClusters
}

func (c lockedClusters) GetCRD(ctx context.Context, gvr schema.GroupVersionResource, ns, name string) (*unstructured.Unstructured, error) {
	defer runtime.Gosched()
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.inner.GetCRD(ctx, gvr, ns, name)
}

func (c lockedClusters) UpdateCRD(ctx context.Context, gvr schema.GroupVersionResource, ns string, obj *unstructured.Unstructured) error {
	defer runtime.Gosched()
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.inner.UpdateCRD(ctx, gvr, ns, obj)
}

type lockedPods struct {
	mu    *sync.Mutex
	inner *rvPods
}

func (p lockedPods) GetPod(ctx context.Context, ns, name string) (*corev1.Pod, error) {
	defer runtime.Gosched()
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.inner.GetPod(ctx, ns, name)
}

func (p lockedPods) ListPods(ctx context.Context, ns, selector string) ([]corev1.Pod, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.inner.ListPods(ctx, ns, selector)
}

func (p lockedPods) UpdatePod(ctx context.Context, ns string, pod *corev1.Pod) (*corev1.Pod, error) {
	defer runtime.Gosched()
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.inner.UpdatePod(ctx, ns, pod)
}

func (p lockedPods) ResizePod(ctx context.Context, ns string, pod *corev1.Pod) (*corev1.Pod, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.inner.ResizePod(ctx, ns, pod)
}

// The same race run for real: a stale holder keeps resizing a recreated pod
// while a later holder writes only the Cluster. Once the later write returns,
// the pod accepts no write from the stale holder.
func TestWriterFencesAStaleHolderRacingAClusterOnlyWrite(t *testing.T) {
	for round := range 300 {
		mu := &sync.Mutex{}
		clusters := lockedClusters{mu: mu, inner: newRVClusters(testLease().Token)}
		pods := lockedPods{mu: mu, inner: newRVPods(0)}
		stale := newTestWriter(t, &budgetGuard{budget: 5 * time.Second}, clusters, pods)
		later := newTestWriter(t, &budgetGuard{budget: 5 * time.Second}, clusters, pods)
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Go(func() {
			<-start
			for range 50 {
				if _, err := stale.ResizePod(context.Background(), testLease(), testPod, warmSize); errors.Is(err, storage.ErrWarmDiskLeaseLost) {
					return
				}
			}
		})
		writesBeforeLater := -1
		wg.Go(func() {
			<-start
			if err := later.UpdateCluster(context.Background(), laterLease(), testCluster, setHibernationOn); err != nil {
				t.Errorf("round %d: later holder: %v", round, err)
			}
			mu.Lock()
			writesBeforeLater = len(pods.inner.tokens)
			mu.Unlock()
		})
		close(start)
		wg.Wait()
		stalePods := strconv.FormatInt(testLease().Token, 10)
		if slices.Contains(pods.inner.tokens[writesBeforeLater:], stalePods) {
			t.Fatalf("round %d: the stale holder wrote the pod after the later write returned: %v from %d", round, pods.inner.tokens, writesBeforeLater)
		}
	}
}

func (p lockedPods) WatchPod(ctx context.Context, ns, name string) (watch.Interface, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.inner.WatchPod(ctx, ns, name)
}
