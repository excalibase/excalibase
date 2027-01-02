package warmpool

import (
	"context"
	"errors"
	"k8s.io/apimachinery/pkg/watch"
	"strconv"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

const testCluster = "proj-abc-postgres"

// rvClusters keeps one Cluster and refuses an update whose resourceVersion is
// not the stored one, as the API server does.
type rvClusters struct {
	obj      *unstructured.Unstructured
	rv       int
	updates  int
	deadline time.Duration
	// beforeUpdate runs once, just before the next update is judged: another
	// holder's write landing between our read and our write.
	beforeUpdate func(*rvClusters)
	// afterGet runs once, right after the next read: another holder's work
	// landing between our check of the Cluster and our next write.
	afterGet func()
}

func newRVClusters(token int64) *rvClusters {
	obj := &unstructured.Unstructured{}
	obj.SetName(testCluster)
	obj.SetNamespace(testNamespace)
	if token > 0 {
		obj.SetAnnotations(map[string]string{LeaseTokenAnnotation: strconv.FormatInt(token, 10)})
	}
	c := &rvClusters{obj: obj, rv: 1}
	c.obj.SetResourceVersion("1")
	return c
}

func (c *rvClusters) GetCRD(_ context.Context, _ schema.GroupVersionResource, _, _ string) (*unstructured.Unstructured, error) {
	read := c.obj.DeepCopy()
	if hook := c.afterGet; hook != nil {
		c.afterGet = nil
		hook()
	}
	return read, nil
}

func (c *rvClusters) UpdateCRD(ctx context.Context, _ schema.GroupVersionResource, _ string, obj *unstructured.Unstructured) error {
	if deadline, ok := ctx.Deadline(); ok {
		c.deadline = time.Until(deadline)
	}
	if hook := c.beforeUpdate; hook != nil {
		c.beforeUpdate = nil
		hook(c)
	}
	if obj.GetResourceVersion() != strconv.Itoa(c.rv) {
		return apierrors.NewConflict(schema.GroupResource{Resource: "clusters"}, obj.GetName(), errors.New("stale"))
	}
	c.rv++
	c.updates++
	c.obj = obj.DeepCopy()
	c.obj.SetResourceVersion(strconv.Itoa(c.rv))
	return nil
}

// stamp is another holder's write: its token on the object, a new resourceVersion.
func (c *rvClusters) stamp(token int64) {
	c.rv++
	annotations := c.obj.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[LeaseTokenAnnotation] = strconv.FormatInt(token, 10)
	c.obj.SetAnnotations(annotations)
	c.obj.SetResourceVersion(strconv.Itoa(c.rv))
}

// rvPods keeps one pod with the same resourceVersion rule, for updates and resizes.
type rvPods struct {
	pod          *corev1.Pod
	rv           int
	updates      int
	resizes      int
	beforeWrite  func(*rvPods)
	resizeFailed error
	updateFailed error
	gone         bool
	// afterList runs once, right after the next list.
	afterList func()
	// tokens is the lease token of every accepted write, in order.
	tokens []string
}

func newRVPods(token int64) *rvPods {
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Name: testPod, Namespace: testNamespace, ResourceVersion: "1",
		Labels: map[string]string{"cnpg.io/cluster": testCluster},
	}}
	pod.Spec.Containers = []corev1.Container{{Name: "postgres", Resources: sizedResources(Size{CPUMilli: 500, MemBytes: 512 * mib})}}
	if token > 0 {
		pod.Annotations = map[string]string{LeaseTokenAnnotation: strconv.FormatInt(token, 10)}
	}
	return &rvPods{pod: pod, rv: 1}
}

func (p *rvPods) GetPod(_ context.Context, _, name string) (*corev1.Pod, error) {
	if p.gone {
		return nil, apierrors.NewNotFound(schema.GroupResource{Resource: "pods"}, name)
	}
	return p.pod.DeepCopy(), nil
}

func (p *rvPods) ListPods(_ context.Context, _, selector string) ([]corev1.Pod, error) {
	listed := []corev1.Pod{*p.pod.DeepCopy()}
	if selector != "cnpg.io/cluster="+p.pod.Labels["cnpg.io/cluster"] {
		listed = nil
	}
	if hook := p.afterList; hook != nil {
		p.afterList = nil
		hook()
	}
	return listed, nil
}

func (p *rvPods) write(pod *corev1.Pod) (*corev1.Pod, error) {
	if hook := p.beforeWrite; hook != nil {
		p.beforeWrite = nil
		hook(p)
	}
	if pod.ResourceVersion != strconv.Itoa(p.rv) {
		return nil, apierrors.NewConflict(schema.GroupResource{Resource: "pods"}, pod.Name, errors.New("stale"))
	}
	p.rv++
	p.pod = pod.DeepCopy()
	p.pod.ResourceVersion = strconv.Itoa(p.rv)
	p.tokens = append(p.tokens, pod.Annotations[LeaseTokenAnnotation])
	return p.pod.DeepCopy(), nil
}

func (p *rvPods) UpdatePod(_ context.Context, _ string, pod *corev1.Pod) (*corev1.Pod, error) {
	if p.updateFailed != nil {
		return nil, p.updateFailed
	}
	written, err := p.write(pod)
	if err == nil {
		p.updates++
	}
	return written, err
}

func (p *rvPods) ResizePod(_ context.Context, _ string, pod *corev1.Pod) (*corev1.Pod, error) {
	if p.resizeFailed != nil {
		return nil, p.resizeFailed
	}
	written, err := p.write(pod)
	if err == nil {
		p.resizes++
	}
	return written, err
}

func (p *rvPods) stamp(token int64) {
	p.rv++
	if p.pod.Annotations == nil {
		p.pod.Annotations = map[string]string{}
	}
	p.pod.Annotations[LeaseTokenAnnotation] = strconv.FormatInt(token, 10)
	p.pod.ResourceVersion = strconv.Itoa(p.rv)
}

// budgetGuard hands back a fixed write budget, or the lease's loss.
type budgetGuard struct {
	budget time.Duration
	err    error
	calls  int
}

func (g *budgetGuard) Guard(context.Context, Lease) (time.Duration, error) {
	g.calls++
	return g.budget, g.err
}

func newTestWriter(t *testing.T, guard LeaseGuard, clusters ClusterAPI, pods PodAPI) *Writer {
	t.Helper()
	writer, err := NewWriter(guard, clusters, pods)
	if err != nil {
		t.Fatal(err)
	}
	return writer
}

func setFenceAnnotation(cluster *unstructured.Unstructured) error {
	annotations := cluster.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations["cnpg.io/fencedInstances"] = `["*"]`
	cluster.SetAnnotations(annotations)
	return nil
}

func storedToken(t *testing.T, annotations map[string]string) int64 {
	t.Helper()
	token, err := strconv.ParseInt(annotations[LeaseTokenAnnotation], 10, 64)
	if err != nil {
		t.Fatalf("token annotation %q: %v", annotations[LeaseTokenAnnotation], err)
	}
	return token
}

func TestWriterStampsItsTokenInTheSameClusterUpdate(t *testing.T) {
	clusters := newRVClusters(3)
	writer := newTestWriter(t, &budgetGuard{budget: 5 * time.Second}, clusters, newRVPods(0))
	if err := writer.UpdateCluster(context.Background(), testLease(), testCluster, setFenceAnnotation); err != nil {
		t.Fatal(err)
	}
	annotations := clusters.obj.GetAnnotations()
	if annotations["cnpg.io/fencedInstances"] != `["*"]` || storedToken(t, annotations) != testLease().Token {
		t.Fatalf("annotations %v", annotations)
	}
	// The claim is one write, the change another; a Cluster already ours is changed in one.
	if clusters.updates != 2 {
		t.Fatalf("%d updates", clusters.updates)
	}
	if err := writer.UpdateCluster(context.Background(), testLease(), testCluster, setFenceAnnotation); err != nil {
		t.Fatal(err)
	}
	if clusters.updates != 3 {
		t.Fatalf("%d updates on a Cluster already ours", clusters.updates)
	}
}

// The token on the object is what fences: a stalled holder whose Guard passed
// still cannot write over a later holder's work.
func TestWriterRefusesAClusterALaterHolderWrote(t *testing.T) {
	clusters := newRVClusters(testLease().Token + 1)
	writer := newTestWriter(t, &budgetGuard{budget: 5 * time.Second}, clusters, newRVPods(0))
	err := writer.UpdateCluster(context.Background(), testLease(), testCluster, setFenceAnnotation)
	if !errors.Is(err, storage.ErrWarmDiskLeaseLost) {
		t.Fatalf("got %v", err)
	}
	if clusters.updates != 0 {
		t.Fatal("a stale holder wrote the cluster")
	}
}

// The review's race: our read sees no newer token, another holder writes, then
// our update lands. The resourceVersion precondition refuses it and the re-read
// sees the newer token.
func TestWriterLosesARaceToALaterHolderOnTheCluster(t *testing.T) {
	clusters := newRVClusters(0)
	clusters.beforeUpdate = func(c *rvClusters) { c.stamp(testLease().Token + 1) }
	writer := newTestWriter(t, &budgetGuard{budget: 5 * time.Second}, clusters, newRVPods(0))
	err := writer.UpdateCluster(context.Background(), testLease(), testCluster, setFenceAnnotation)
	if !errors.Is(err, storage.ErrWarmDiskLeaseLost) {
		t.Fatalf("got %v", err)
	}
	if _, fenced := clusters.obj.GetAnnotations()["cnpg.io/fencedInstances"]; fenced {
		t.Fatal("the stale write landed")
	}
}

// A conflict from someone who is not a holder (the operator writing status) is retried.
func TestWriterRetriesAnOrdinaryConflict(t *testing.T) {
	clusters := newRVClusters(0)
	clusters.beforeUpdate = func(c *rvClusters) { c.rv++; c.obj.SetResourceVersion(strconv.Itoa(c.rv)) }
	writer := newTestWriter(t, &budgetGuard{budget: 5 * time.Second}, clusters, newRVPods(0))
	if err := writer.UpdateCluster(context.Background(), testLease(), testCluster, setFenceAnnotation); err != nil {
		t.Fatal(err)
	}
	if clusters.updates != 2 || clusters.obj.GetAnnotations()["cnpg.io/fencedInstances"] != `["*"]` {
		t.Fatalf("%d updates, annotations %v", clusters.updates, clusters.obj.GetAnnotations())
	}
}

func TestWriterBoundsTheWriteByTheLeaseLeft(t *testing.T) {
	clusters := newRVClusters(0)
	writer := newTestWriter(t, &budgetGuard{budget: 3 * time.Second}, clusters, newRVPods(0))
	if err := writer.UpdateCluster(context.Background(), testLease(), testCluster, setFenceAnnotation); err != nil {
		t.Fatal(err)
	}
	if clusters.deadline <= 0 || clusters.deadline > 3*time.Second {
		t.Fatalf("the write ran with %v left", clusters.deadline)
	}
}

func TestWriterStopsOnALostLeaseBeforeReading(t *testing.T) {
	clusters := newRVClusters(0)
	writer := newTestWriter(t, &budgetGuard{err: storage.ErrWarmDiskLeaseLost}, clusters, newRVPods(0))
	if err := writer.UpdateCluster(context.Background(), testLease(), testCluster, setFenceAnnotation); !errors.Is(err, storage.ErrWarmDiskLeaseLost) {
		t.Fatalf("got %v", err)
	}
	if clusters.updates != 0 {
		t.Fatal("wrote without a lease")
	}
}

func TestWriterRefusesATokenItCannotRead(t *testing.T) {
	clusters := newRVClusters(0)
	clusters.obj.SetAnnotations(map[string]string{LeaseTokenAnnotation: "seven"})
	writer := newTestWriter(t, &budgetGuard{budget: 5 * time.Second}, clusters, newRVPods(0))
	if err := writer.UpdateCluster(context.Background(), testLease(), testCluster, setFenceAnnotation); err == nil {
		t.Fatal("an unreadable token was overwritten")
	}
}

func TestWriterResizesThePodAfterStampingIt(t *testing.T) {
	pods := newRVPods(0)
	writer := newTestWriter(t, &budgetGuard{budget: 5 * time.Second}, newRVClusters(0), pods)
	warm := Size{CPUMilli: 20, MemBytes: 128 * mib}
	if _, err := writer.ResizePod(context.Background(), testLease(), testPod, warm); err != nil {
		t.Fatal(err)
	}
	if storedToken(t, pods.pod.Annotations) != testLease().Token || pods.resizes != 1 {
		t.Fatalf("annotations %v, %d resizes", pods.pod.Annotations, pods.resizes)
	}
	got := pods.pod.Spec.Containers[0].Resources
	if got.Requests.Cpu().MilliValue() != 20 || got.Limits.Memory().Value() != 128*mib {
		t.Fatalf("resources %+v", got)
	}
}

func TestWriterRefusesAPodALaterHolderWrote(t *testing.T) {
	pods := newRVPods(testLease().Token + 1)
	writer := newTestWriter(t, &budgetGuard{budget: 5 * time.Second}, newRVClusters(0), pods)
	_, err := writer.ResizePod(context.Background(), testLease(), testPod, Size{CPUMilli: 20, MemBytes: 128 * mib})
	if !errors.Is(err, storage.ErrWarmDiskLeaseLost) || pods.resizes != 0 {
		t.Fatalf("got %v, %d resizes", err, pods.resizes)
	}
}

// The shrink in the review's race: the later holder stamps the pod between our
// read and our resize. The resize carries the resourceVersion we read, so it is
// refused, and the re-read sees the newer token.
func TestWriterLosesARaceToALaterHolderOnThePod(t *testing.T) {
	pods := newRVPods(testLease().Token)
	pods.beforeWrite = func(p *rvPods) { p.stamp(testLease().Token + 1) }
	writer := newTestWriter(t, &budgetGuard{budget: 5 * time.Second}, newRVClusters(0), pods)
	_, err := writer.ResizePod(context.Background(), testLease(), testPod, Size{CPUMilli: 20, MemBytes: 128 * mib})
	if !errors.Is(err, storage.ErrWarmDiskLeaseLost) {
		t.Fatalf("got %v", err)
	}
	if pods.pod.Spec.Containers[0].Resources.Limits.Memory().Value() != 512*mib {
		t.Fatal("the stale shrink landed on the pod")
	}
}

func TestWriterStampPodMarksThePodForTheLease(t *testing.T) {
	pods := newRVPods(0)
	writer := newTestWriter(t, &budgetGuard{budget: 5 * time.Second}, newRVClusters(0), pods)
	if _, err := writer.StampPod(context.Background(), testLease(), testPod); err != nil {
		t.Fatal(err)
	}
	if storedToken(t, pods.pod.Annotations) != testLease().Token {
		t.Fatalf("annotations %v", pods.pod.Annotations)
	}
}

func TestWriterReportsAFailedResize(t *testing.T) {
	pods := newRVPods(testLease().Token)
	pods.resizeFailed = errors.New("resize refused")
	writer := newTestWriter(t, &budgetGuard{budget: 5 * time.Second}, newRVClusters(0), pods)
	if _, err := writer.ResizePod(context.Background(), testLease(), testPod, Size{CPUMilli: 20, MemBytes: 128 * mib}); err == nil {
		t.Fatal("a refused resize passed")
	}
}

func TestNewWriterNeedsAllParts(t *testing.T) {
	if _, err := NewWriter(nil, newRVClusters(0), newRVPods(0)); err == nil {
		t.Error("no guard accepted")
	}
	if _, err := NewWriter(&budgetGuard{}, nil, newRVPods(0)); err == nil {
		t.Error("no cluster API accepted")
	}
	if _, err := NewWriter(&budgetGuard{}, newRVClusters(0), nil); err == nil {
		t.Error("no pod API accepted")
	}
}

func TestSizedResourcesSetRequestsEqualToLimits(t *testing.T) {
	got := sizedResources(Size{CPUMilli: 20, MemBytes: 128 * mib})
	if !got.Requests.Cpu().Equal(resource.MustParse("20m")) || !got.Limits.Cpu().Equal(*got.Requests.Cpu()) ||
		!got.Limits.Memory().Equal(*got.Requests.Memory()) {
		t.Fatalf("got %+v: a Guaranteed pod must stay Guaranteed through a resize", got)
	}
}

// CNPG recreates the pod without our annotation (a cool and a warm, a roll, a
// drain). The new pod's missing token must not read as "no one": the Cluster's
// token stands for it, so a stale holder cannot resize the new pod (review of
// PR 1001, finding 1).
func TestWriterRefusesARecreatedPodWhoseClusterALaterHolderClaimed(t *testing.T) {
	pods := newRVPods(0)
	clusters := newRVClusters(testLease().Token + 1)
	writer := newTestWriter(t, &budgetGuard{budget: 5 * time.Second}, clusters, pods)
	_, err := writer.ResizePod(context.Background(), testLease(), testPod, Size{CPUMilli: 20, MemBytes: 128 * mib})
	if !errors.Is(err, storage.ErrWarmDiskLeaseLost) {
		t.Fatalf("got %v", err)
	}
	if pods.resizes != 0 || pods.updates != 0 || clusters.updates != 0 {
		t.Fatalf("a stale holder wrote: %d resizes, %d pod updates, %d cluster updates", pods.resizes, pods.updates, clusters.updates)
	}
	if _, err := writer.StampPod(context.Background(), testLease(), testPod); !errors.Is(err, storage.ErrWarmDiskLeaseLost) {
		t.Fatalf("stamp: got %v", err)
	}
}

// A holder claims the Cluster before its first pod write, so every later holder
// meets its token there even when the pod it wrote is gone.
func TestWriterClaimsTheClusterBeforeItsFirstPodWrite(t *testing.T) {
	pods := newRVPods(0)
	clusters := newRVClusters(testLease().Token - 1)
	writer := newTestWriter(t, &budgetGuard{budget: 5 * time.Second}, clusters, pods)
	if _, err := writer.ResizePod(context.Background(), testLease(), testPod, Size{CPUMilli: 20, MemBytes: 128 * mib}); err != nil {
		t.Fatal(err)
	}
	if storedToken(t, clusters.obj.GetAnnotations()) != testLease().Token || clusters.updates != 1 {
		t.Fatalf("cluster annotations %v after %d updates", clusters.obj.GetAnnotations(), clusters.updates)
	}
	if _, err := writer.ResizePod(context.Background(), testLease(), testPod, Size{CPUMilli: 500, MemBytes: 512 * mib}); err != nil {
		t.Fatal(err)
	}
	if clusters.updates != 1 {
		t.Fatalf("a cluster already ours was written again: %d updates", clusters.updates)
	}
}

// A pod that names no Cluster cannot have its lease checked, so it is not written.
func TestWriterRefusesAPodThatNamesNoCluster(t *testing.T) {
	pods := newRVPods(0)
	delete(pods.pod.Labels, "cnpg.io/cluster")
	writer := newTestWriter(t, &budgetGuard{budget: 5 * time.Second}, newRVClusters(0), pods)
	if _, err := writer.ResizePod(context.Background(), testLease(), testPod, Size{CPUMilli: 20, MemBytes: 128 * mib}); err == nil {
		t.Fatal("a pod with no cluster was resized")
	}
	if pods.resizes != 0 || pods.updates != 0 {
		t.Fatal("a pod with no cluster was written")
	}
}

func (p *rvPods) WatchPod(context.Context, string, string) (watch.Interface, error) {
	return nil, errors.New("no watch here")
}
