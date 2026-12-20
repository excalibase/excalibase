//go:build k3d

package service

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// The held copy of an app's disk on a real cluster whose project namespace enforces baseline exactly as client.go makes
// it (labels, policies, quota, limit range). A fake client does not enforce pod security, so it proves nothing here.
//
//	B57_ADMIN_KUBECONFIG    cluster admin: makes the namespace and the fixture
//	B57_TENANT_KUBECONFIG   the same cluster as provisioning's service account, holding only the chart's tenant role
//	B57_RUNTIME_CLASS       the pod runtime (the k3d cluster has no gVisor; the run says which it used)
//	B57_IMAGE               the tools image, loaded into the nodes
//
// Run: go test ./internal/service/ -tags k3d -run TestK3dHeldAppDisk -v -count=1 -timeout 20m
const k3dNamespace = testDeletingNS

type k3dWorld struct {
	admin    kubernetes.Interface
	tenant   *k8s.Client
	opts     k8s.DiskJobOptions
	app      *apphost.App
	streamed atomic.Int32
}

func k3dEnv(t *testing.T, name string) string {
	t.Helper()
	value := os.Getenv(name)
	if value == "" {
		t.Skipf("%s is not set: this runs against a k3d cluster (scripts/k3d-app-disk-baseline.sh)", name)
	}
	return value
}

// countingStreamer counts the disks that were asked for and read.
type countingStreamer struct {
	AppDiskStreamer
	world *k3dWorld
}

func (c countingStreamer) StreamAppDisk(ctx context.Context, ns, appID string, disk apphost.AppDisk, dst io.Writer) error {
	c.world.streamed.Add(1)
	return c.AppDiskStreamer.StreamAppDisk(ctx, ns, appID, disk, dst)
}

func newK3dWorld(t *testing.T) *k3dWorld {
	t.Helper()
	adminPath, tenantPath := k3dEnv(t, "B57_ADMIN_KUBECONFIG"), k3dEnv(t, "B57_TENANT_KUBECONFIG")
	config, err := clientcmd.BuildConfigFromFlags("", adminPath)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := kubernetes.NewForConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	access := k8s.ProjectAccess{ClusterRole: "excalibase-provisioning-project", ServiceAccount: "provisioning", Namespace: "excalibase"}
	adminClient, err := k8s.NewClientWith(k8s.ClientOptions{KubeconfigPath: adminPath})
	if err != nil {
		t.Fatal(err)
	}
	tenant, err := k8s.NewClientWith(k8s.ClientOptions{KubeconfigPath: tenantPath})
	if err != nil {
		t.Fatal(err)
	}
	w := &k3dWorld{admin: admin, tenant: tenant.WithProjectAccess(access),
		opts: k8s.DiskJobOptions{Image: k3dEnv(t, "B57_IMAGE"), RuntimeClass: k3dEnv(t, "B57_RUNTIME_CLASS"), Timeout: 10 * time.Minute},
		app:  &apphost.App{ID: "app-01hb57", ProjectID: testDeletingProj, Name: "keeper", Disk: &apphost.AppDisk{MountPath: "/data", Size: "1Gi"}}}
	ctx := context.Background()
	// The namespace is made by the code that makes every project namespace.
	if err := adminClient.WithProjectAccess(access).CreateProjectNamespace(ctx, k3dNamespace, "org1"); err != nil {
		t.Fatalf("create the project namespace: %v", err)
	}
	t.Cleanup(func() {
		_ = admin.CoreV1().Namespaces().Delete(context.Background(), k3dNamespace, metav1.DeleteOptions{})
	})
	ns, _ := admin.CoreV1().Namespaces().Get(ctx, k3dNamespace, metav1.GetOptions{})
	t.Logf("namespace labels: %v", ns.Labels)
	if ns.Labels["pod-security.kubernetes.io/enforce"] != "baseline" {
		t.Fatalf("the namespace must enforce baseline: %v", ns.Labels)
	}
	return w
}

// k3dFiles is what the app wrote: owners and modes that only root with DAC_OVERRIDE can all read.
var k3dFiles = map[string]struct {
	uid, gid int
	mode     int64
	body     string
}{
	"./pub.txt":            {0, 0, 0o644, "world readable\n"},
	"./secret.key":         {1000, 1000, 0o600, "top secret\n"},
	"./sub/www.conf":       {33, 33, 0o640, "www\n"},
	"./sub/deep/nobody.db": {65534, 65534, 0o600, "nobody only\n"},
	"./locked.bin":         {1234, 5678, 0o000, "no access at all\n"},
}

const k3dFixtureScript = `set -e
cd /disk
mkdir -p sub/deep
printf 'world readable\n' > pub.txt;          chmod 0644 pub.txt
printf 'top secret\n' > secret.key;           chown 1000:1000 secret.key;  chmod 0600 secret.key
printf 'www\n' > sub/www.conf;                chown 33:33 sub/www.conf;    chmod 0640 sub/www.conf
printf 'nobody only\n' > sub/deep/nobody.db;  chown 65534:65534 sub/deep/nobody.db; chmod 0600 sub/deep/nobody.db
printf 'no access at all\n' > locked.bin;     chown 1234:5678 locked.bin;  chmod 0000 locked.bin
chown 2000:2000 sub/deep; chmod 0700 sub/deep
ln -s pub.txt link
sync`

func (w *k3dWorld) writeFixture(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	if err := w.tenant.CreateAppDisk(ctx, k3dNamespace, w.app, "local-path", w.opts); err != nil {
		t.Fatalf("make the app's disk: %v", err)
	}
	root := int64(0)
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "fixture-writer", Namespace: k3dNamespace},
		Spec: corev1.PodSpec{RestartPolicy: corev1.RestartPolicyNever, RuntimeClassName: &w.opts.RuntimeClass,
			Volumes: []corev1.Volume{{Name: "d", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: k8s.AppDiskClaimName(w.app.ID, 0)}}}},
			Containers: []corev1.Container{{Name: "w", Image: w.opts.Image, Command: []string{"sh", "-c", k3dFixtureScript},
				VolumeMounts: []corev1.VolumeMount{{Name: "d", MountPath: "/disk"}}, SecurityContext: &corev1.SecurityContext{RunAsUser: &root}}}}}
	if _, err := w.admin.CoreV1().Pods(k3dNamespace).Create(ctx, pod, metav1.CreateOptions{}); err != nil {
		t.Fatalf("the fixture writer is refused: %v", err)
	}
	k3dWait(t, 3*time.Minute, "the fixture writer to finish", func() bool {
		p, err := w.admin.CoreV1().Pods(k3dNamespace).Get(ctx, "fixture-writer", metav1.GetOptions{})
		if err == nil && p.Status.Phase == corev1.PodFailed {
			t.Fatalf("the fixture writer failed: %s", p.Status.Message)
		}
		return err == nil && p.Status.Phase == corev1.PodSucceeded
	})
	_ = w.admin.CoreV1().Pods(k3dNamespace).Delete(ctx, "fixture-writer", metav1.DeleteOptions{})
	k3dWait(t, time.Minute, "the fixture writer to go", func() bool {
		_, err := w.admin.CoreV1().Pods(k3dNamespace).Get(ctx, "fixture-writer", metav1.GetOptions{})
		return err != nil
	})
}

func k3dWait(t *testing.T, limit time.Duration, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(limit); time.Now().Before(deadline); time.Sleep(time.Second) {
		if done() {
			return
		}
	}
	t.Fatalf("gave up waiting for %s", what)
}

// service wires the real deletion steps to a writer that reads the disk through the real cluster.
func (w *k3dWorld) service(t *testing.T) (*ProvisioningService, *fakeUploader, *fakeHeldRecords) {
	t.Helper()
	svc, _, _ := setupDeletionTest(t)
	svc.SetFeatures(features.NewStatic())
	svc.SetBackupPurger(newTestPurger(newFakeObjectDeleter()))
	records, uploader := newFakeHeldRecords(), &fakeUploader{}
	creds := &domain.S3Credentials{Bucket: heldTestBucket, AccessKeyID: "k", SecretAccessKey: "s"}
	open := func(context.Context, *domain.S3Credentials) (ObjectUploader, error) { return uploader, nil }
	writer := NewHeldAppDiskWriter(records, fakeHomes{container: heldTestContainer}, fakeApps{apps: []*apphost.App{w.app}},
		StaticBackupStorage(creds), open, features.NewStatic())
	writer.SetStreamer(domain.ModeK8s, countingStreamer{NewPodAppDiskStreamer(w.tenant, w.opts), w})
	svc.SetHeldAppDiskWriter(writer)
	return svc, uploader, records
}

func TestK3dHeldAppDisk(t *testing.T) {
	w := newK3dWorld(t)
	w.writeFixture(t)
	t.Logf("runtime class: %s (gVisor is not on this cluster)", w.opts.RuntimeClass)

	t.Run("the control: the old reader pod is refused by baseline, the new one is admitted", w.oldAndNewSpec)
	t.Run("a delete keeps the copy with every file, owner and mode", w.deleteKeepsTheCopy)
	t.Run("a delete that also deletes the backups takes no copy", w.deleteWithoutBackupsTakesNoCopy)
	t.Run("a pod the quota refuses fails at once and keeps the project", func(t *testing.T) { w.refusedAtOnce(t, "quota") })
	t.Run("a pod pod security refuses fails at once and keeps the project", func(t *testing.T) { w.refusedAtOnce(t, "security") })
	t.Run("the reader pod can make no connection", w.readerReachesNothing)
}

// probe runs one connection attempt, after a wait: kube-router (k3s) puts a new pod's firewall in place a moment after
// the pod starts, so a connection made in the first second is not yet fenced.
// from a pod in the namespace and says whether it connected. fenced gives the pod the
// disk jobs' label, which is what the egress policy selects.
func (w *k3dWorld) probe(t *testing.T, name string, fenced bool, target string) bool {
	t.Helper()
	ctx := context.Background()
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: k3dNamespace, Labels: map[string]string{"probe": name}},
		Spec: corev1.PodSpec{RestartPolicy: corev1.RestartPolicyNever, RuntimeClassName: &w.opts.RuntimeClass,
			Containers: []corev1.Container{{Name: "p", Image: w.opts.Image, Command: []string{"sh", "-c", "sleep 8; nc -w 4 -z " + target}}}}}
	if fenced {
		pod.Labels["excalibase.io/app-disk-job"] = w.app.ID
	}
	if _, err := w.admin.CoreV1().Pods(k3dNamespace).Create(ctx, pod, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = w.admin.CoreV1().Pods(k3dNamespace).Delete(ctx, name, metav1.DeleteOptions{GracePeriodSeconds: new(int64)})
	}()
	var phase corev1.PodPhase
	k3dWait(t, 2*time.Minute, name+" to end", func() bool {
		p, err := w.admin.CoreV1().Pods(k3dNamespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return false
		}
		phase = p.Status.Phase
		return phase == corev1.PodSucceeded || phase == corev1.PodFailed
	})
	return phase == corev1.PodSucceeded
}

// The reader needs no network: its data leaves through exec. Each target is tried from a pod that wears the disk jobs'
// label and, as the control, from a pod that does not: the second must connect, or the first proves nothing.
func (w *k3dWorld) readerReachesNothing(t *testing.T) {
	ctx := context.Background()
	listener := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "listener", Namespace: k3dNamespace},
		Spec: corev1.PodSpec{RuntimeClassName: &w.opts.RuntimeClass, Containers: []corev1.Container{{Name: "l", Image: w.opts.Image,
			Command: []string{"sh", "-c", "while true; do nc -l -p 8080 >/dev/null; done"}}}}}
	if _, err := w.admin.CoreV1().Pods(k3dNamespace).Create(ctx, listener, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	var listenerIP string
	k3dWait(t, 2*time.Minute, "the listener", func() bool {
		p, _ := w.admin.CoreV1().Pods(k3dNamespace).Get(ctx, "listener", metav1.GetOptions{})
		listenerIP = p.Status.PodIP
		return p.Status.Phase == corev1.PodRunning && listenerIP != ""
	})
	api, _ := w.admin.CoreV1().Services("default").Get(ctx, "kubernetes", metav1.GetOptions{})
	dns, _ := w.admin.CoreV1().Services("kube-system").Get(ctx, "kube-dns", metav1.GetOptions{})
	nodes, _ := w.admin.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	nodeIP := nodes.Items[0].Status.Addresses[0].Address
	targets := map[string]string{
		"a pod of the same namespace": listenerIP + " 8080",
		"the cluster's API server":    api.Spec.ClusterIP + " 443",
		"the cluster's DNS":           dns.Spec.ClusterIP + " 53",
		"the node":                    nodeIP + " 6443",
		"the outside world":           "1.1.1.1 443",
	}
	for what, target := range targets {
		control := w.probe(t, "control", false, target)
		fenced := w.probe(t, "fenced", true, target)
		t.Logf("%-28s %-18s a pod without the label connects: %-5v, the reader pod connects: %v", what, target, control, fenced)
		if control && fenced {
			t.Errorf("the reader pod reaches %s", what)
		}
	}
	// What makes the block the policy's doing: with the policy gone, the same pod connects.
	policies := w.admin.NetworkingV1().NetworkPolicies(k3dNamespace)
	if err := policies.Delete(ctx, "app-disk-job-no-egress", metav1.DeleteOptions{}); err != nil {
		t.Fatalf("the egress policy was not made by the reader: %v", err)
	}
	time.Sleep(3 * time.Second)
	if !w.probe(t, "unfenced", true, listenerIP+" 8080") {
		t.Error("without the policy the labelled pod must connect, or its block was not the policy's")
	}
}

func (w *k3dWorld) readerPod(name string, capability corev1.Capability) *corev1.Pod {
	root := int64(0)
	no, yes := false, true
	return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: k3dNamespace},
		Spec: corev1.PodSpec{RestartPolicy: corev1.RestartPolicyNever, RuntimeClassName: &w.opts.RuntimeClass,
			Containers: []corev1.Container{{Name: "disk", Image: w.opts.Image, Command: []string{"sleep", "5"},
				SecurityContext: &corev1.SecurityContext{RunAsUser: &root, AllowPrivilegeEscalation: &no, ReadOnlyRootFilesystem: &yes,
					Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}, Add: []corev1.Capability{capability}}},
				Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m"), corev1.ResourceMemory: resource.MustParse("64Mi")},
					Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m"), corev1.ResourceMemory: resource.MustParse("64Mi")}}}}}}
}

func (w *k3dWorld) oldAndNewSpec(t *testing.T) {
	ctx := context.Background()
	_, err := w.admin.CoreV1().Pods(k3dNamespace).Create(ctx, w.readerPod("old-reader", "DAC_READ_SEARCH"), metav1.CreateOptions{})
	if err == nil || !strings.Contains(err.Error(), `violates PodSecurity "baseline:latest"`) {
		t.Fatalf("baseline must refuse DAC_READ_SEARCH (the bug): %v", err)
	}
	t.Logf("old capability refused: %v", err)
	if _, err := w.admin.CoreV1().Pods(k3dNamespace).Create(ctx, w.readerPod("new-reader", "DAC_OVERRIDE"), metav1.CreateOptions{}); err != nil {
		t.Fatalf("baseline must admit DAC_OVERRIDE: %v", err)
	}
	_ = w.admin.CoreV1().Pods(k3dNamespace).Delete(ctx, "new-reader", metav1.DeleteOptions{GracePeriodSeconds: new(int64)})
}

func (w *k3dWorld) deleteKeepsTheCopy(t *testing.T) {
	svc, uploader, records := w.service(t)
	started := time.Now()
	if err := svc.Deprovision(context.Background(), testDeletingProj); err != nil {
		t.Fatalf("the delete must finish: %v", err)
	}
	t.Logf("delete finished in %s", time.Since(started))
	t.Logf("held backup record: %+v", records.only(t))
	zipped, err := gzip.NewReader(bytes.NewReader(uploader.body))
	if err != nil {
		t.Fatalf("no held tar was stored (key %q): %v", uploader.key, err)
	}
	seen := map[string]bool{}
	reader := tar.NewReader(zipped)
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(reader)
		t.Logf("%-24s uid=%-5d gid=%-5d mode=%04o type=%c", header.Name, header.Uid, header.Gid, header.Mode&0o7777, header.Typeflag)
		want, ok := k3dFiles[header.Name]
		if !ok {
			continue
		}
		seen[header.Name] = true
		if header.Uid != want.uid || header.Gid != want.gid || header.Mode&0o7777 != want.mode || string(body) != want.body {
			t.Errorf("%s: uid %d gid %d mode %04o body %q, want %+v", header.Name, header.Uid, header.Gid, header.Mode&0o7777, body, want)
		}
	}
	for name := range k3dFiles {
		if !seen[name] {
			t.Errorf("%s is missing from the held tar", name)
		}
	}
}

func (w *k3dWorld) deleteWithoutBackupsTakesNoCopy(t *testing.T) {
	svc, uploader, records := w.service(t)
	before := w.streamed.Load()
	if err := svc.DeprovisionWithOptions(context.Background(), testDeletingProj, DeprovisionOptions{DeleteBackups: DeleteBackupsOption(true)}); err != nil {
		t.Fatalf("the delete must finish: %v", err)
	}
	jobs, _ := w.admin.BatchV1().Jobs(k3dNamespace).List(context.Background(), metav1.ListOptions{LabelSelector: "excalibase.io/app-disk-job"})
	if w.streamed.Load() != before || uploader.key != "" || len(records.records) != 0 {
		t.Fatalf("no copy may be taken: %d disks read, object %q, %d records", w.streamed.Load()-before, uploader.key, len(records.records))
	}
	for _, job := range jobs.Items {
		if strings.HasPrefix(job.Name, "app-disk-read-") && time.Since(job.CreationTimestamp.Time) < time.Minute {
			t.Fatalf("a reader job was started: %s", job.Name)
		}
	}
}

// refusedAtOnce makes the cluster refuse the reader pod for real (a quota with no pod left; the namespace raised to
// restricted, which refuses a root reader) and expects the delete to stop within seconds, not the 5 minute start timeout.
func (w *k3dWorld) refusedAtOnce(t *testing.T, how string) {
	ctx := context.Background()
	switch how {
	case "quota":
		quota := &corev1.ResourceQuota{ObjectMeta: metav1.ObjectMeta{Name: "b57-no-pods", Namespace: k3dNamespace},
			Spec: corev1.ResourceQuotaSpec{Hard: corev1.ResourceList{corev1.ResourcePods: resource.MustParse("0")}}}
		if _, err := w.admin.CoreV1().ResourceQuotas(k3dNamespace).Create(ctx, quota, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = w.admin.CoreV1().ResourceQuotas(k3dNamespace).Delete(ctx, "b57-no-pods", metav1.DeleteOptions{})
		})
	case "security":
		patch := []byte(`{"metadata":{"labels":{"pod-security.kubernetes.io/enforce":"restricted"}}}`)
		if _, err := w.admin.CoreV1().Namespaces().Patch(ctx, k3dNamespace, "application/merge-patch+json", patch, metav1.PatchOptions{}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			back := []byte(`{"metadata":{"labels":{"pod-security.kubernetes.io/enforce":"baseline"}}}`)
			_, _ = w.admin.CoreV1().Namespaces().Patch(ctx, k3dNamespace, "application/merge-patch+json", back, metav1.PatchOptions{})
		})
	}
	svc, uploader, _ := w.service(t)
	started := time.Now()
	err := svc.Deprovision(ctx, testDeletingProj)
	took := time.Since(started)
	t.Logf("%s: the delete stopped after %s with: %v", how, took, err)
	if err == nil || took > 45*time.Second {
		t.Fatalf("the delete must fail at once (took %s): %v", took, err)
	}
	if !strings.Contains(err.Error(), "the project was kept: the copy of an app's disk could not be made") {
		t.Errorf("the reason is missing: %v", err)
	}
	for _, internal := range []string{k3dNamespace, "app-disk-read", "PodSecurity", "b57-no-pods", "forbidden"} {
		if strings.Contains(err.Error(), internal) {
			t.Errorf("the reason leaks %q: %v", internal, err)
		}
	}
	if uploader.key != "" {
		t.Error("nothing is stored")
	}
	inst, _ := svc.store.FindByProjectID(testDeletingProj)
	if inst == nil || inst.DeletionStep != domain.DeletionStepWriteHeldAppDisks {
		t.Fatalf("the project is kept, at the copy step: %+v", inst)
	}
}
