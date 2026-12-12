//go:build live

package k8s

import (
	"context"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/yaml"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

const (
	tenantRolePath          = "../../../charts/provisioning/templates/tenant-role.yaml"
	liveSecondPrivateImage  = liveRegistry + "/private/web:2"
	livePlatformAccountName = "platform-under-test"
)

// Run with: go test ./internal/k8s/ -tags=live -run TestK3sPreparedDiskSwitch -v -count=1 -timeout 30m
// EXC-917: with the platform's own project-namespace role (no cluster-admin), a private image and a pull login,
// the spare Job pulls the new image on the old pod's node without starting it, the switch then happens, and
// the old pod is gone, with the disk's data kept.
func TestK3sPreparedDiskSwitch(t *testing.T) {
	g := startGVisorK3s(t, gvisorPlatformSystrap)
	g.startPrivateRegistry(t)
	g.pushPrivateImage(t)
	g.pushPrivateTag(t, "push2", liveSecondPrivateImage)
	namespace := g.createNamespace(t, "org1-proj-prep")
	platform := g.platformClient(t, namespace)
	auth := &RegistryAuth{Registry: liveRegistry, Username: liveRegistryUser, Password: liveRegistryPass}

	app := liveApp("prep", livePrivateImage, 8080)
	app.Disk = &apphost.AppDisk{MountPath: "/data", Size: "1Gi"}
	first := g.renderPrepared(t, namespace, app, "dep-1", auth)
	ctx := context.Background()
	if err := platform.ApplyAppWorkload(ctx, namespace, first); err != nil {
		t.Fatalf("apply the first deploy as the platform: %v", err)
	}
	if err := platform.WaitForAppRollout(ctx, namespace, AppObjectName(app.Name), "dep-1", 5*time.Minute); err != nil {
		g.logPullDiagnostics(t, namespace)
		t.Fatalf("first rollout: %v", err)
	}
	old := g.appPodByID(t, namespace, app.ID)
	g.exec(t, old, "echo kept-across-restarts > /data/proof.txt && sync")

	app.Image = liveSecondPrivateImage
	second := g.renderPrepared(t, namespace, app, "dep-2", auth)
	seen := g.watchSpare(t, namespace)
	if err := platform.PrepareAppSwitch(ctx, namespace, AppObjectName(app.Name), second, 4*time.Minute); err != nil {
		g.logPullDiagnostics(t, namespace)
		t.Fatalf("prepare as the platform: %v", err)
	}
	seen.assertSpareRanAndNeverStartedItsContainer(t)
	if still, err := g.clientset.AppsV1().Deployments(namespace).Get(ctx, AppObjectName(app.Name), metav1.GetOptions{}); err != nil ||
		still.Annotations[appDeployAnnotation] != "dep-1" {
		t.Fatalf("preparing must not touch the Deployment: %v %v", err, still)
	}
	assertOnePodMountsTheDisk(t, g, namespace, app)

	if err := platform.ApplyAppWorkload(ctx, namespace, second); err != nil {
		t.Fatalf("apply the second deploy as the platform: %v", err)
	}
	if err := platform.WaitForAppRollout(ctx, namespace, AppObjectName(app.Name), "dep-2", 5*time.Minute); err != nil {
		g.logPullDiagnostics(t, namespace)
		t.Fatalf("second rollout: %v", err)
	}
	g.assertOldPodGone(t, namespace, old.Name)
	g.assertProof(t, namespace, app, "after the prepared switch")
	assertNothingOfThePrepareLeft(t, g, namespace)
}

func (g *gvisorCluster) renderPrepared(t *testing.T, namespace string, app *apphost.App, deployID string, auth *RegistryAuth) *AppWorkload {
	t.Helper()
	workload, err := RenderAppWorkload(namespace, app, nil, AppRenderOptions{TmpPercent: 25, RuntimeClass: gvisorRuntimeClass,
		Route: liveRoute, DeployID: deployID, DiskStorageClass: liveDiskStorageClass, PullAuth: auth})
	if err != nil {
		t.Fatalf("render %s: %v", deployID, err)
	}
	return workload
}

// flagGatedRules matches one feature-gated block of the chart template, directives included.
var flagGatedRules = regexp.MustCompile(`(?s)\{\{-? if [^}]*\}\}.*?\{\{-? end \}\}\n?`)

// platformClient is a client that holds only the platform's project-namespace role, taken from the chart.
// The chart's role does not name the ingress of an app's route, which the platform's own release grants, so
// that one rule is added.
func (g *gvisorCluster) platformClient(t *testing.T, namespace string) *Client {
	t.Helper()
	ctx := context.Background()
	raw, err := os.ReadFile(tenantRolePath)
	if err != nil {
		t.Fatalf("read the chart's tenant role: %v", err)
	}
	var cluster rbacv1.ClusterRole
	// The role as Helm renders it by default: a feature's rules inside {{- if }} ... {{- end }} stay out.
	rendered := flagGatedRules.ReplaceAllString(strings.SplitN(string(raw), "\n---\n", 2)[0], "")
	if err := yaml.Unmarshal([]byte(rendered), &cluster); err != nil || len(cluster.Rules) == 0 {
		t.Fatalf("parse the chart's tenant role: %v (%d rules)", err, len(cluster.Rules))
	}
	rules := append(cluster.Rules, rbacv1.PolicyRule{APIGroups: []string{"networking.k8s.io"}, Resources: []string{"ingresses"},
		Verbs: []string{"get", "list", "watch", "create", "update", "patch", "delete"}})
	g.mustCreateRBAC(t, ctx, namespace, rules)
	token, err := g.clientset.CoreV1().ServiceAccounts(namespace).CreateToken(ctx, livePlatformAccountName,
		&authenticationv1.TokenRequest{Spec: authenticationv1.TokenRequestSpec{}}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("token for the platform's account: %v", err)
	}
	cfg := rest.CopyConfig(g.client.restConfig)
	cfg.CertData, cfg.KeyData, cfg.CertFile, cfg.KeyFile = nil, nil, "", ""
	cfg.Username, cfg.Password = "", ""
	cfg.BearerToken = token.Status.Token
	clientset, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := clientset.CoreV1().Pods("kube-system").List(ctx, metav1.ListOptions{}); !apierrors.IsForbidden(err) {
		t.Fatalf("the platform's account must hold only its namespace, listing kube-system gave %v", err)
	}
	return &Client{clientset: clientset, dynamicClient: dyn, restConfig: cfg, projectAccess: testAccess}
}

func (g *gvisorCluster) mustCreateRBAC(t *testing.T, ctx context.Context, namespace string, rules []rbacv1.PolicyRule) {
	t.Helper()
	account := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: livePlatformAccountName, Namespace: namespace}}
	role := &rbacv1.Role{ObjectMeta: metav1.ObjectMeta{Name: livePlatformAccountName, Namespace: namespace}, Rules: rules}
	binding := &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Name: livePlatformAccountName, Namespace: namespace},
		RoleRef:  rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "Role", Name: role.Name},
		Subjects: []rbacv1.Subject{{Kind: "ServiceAccount", Name: account.Name, Namespace: namespace}}}
	if _, err := g.clientset.CoreV1().ServiceAccounts(namespace).Create(ctx, account, metav1.CreateOptions{}); err != nil {
		t.Fatalf("service account: %v", err)
	}
	if _, err := g.clientset.RbacV1().Roles(namespace).Create(ctx, role, metav1.CreateOptions{}); err != nil {
		t.Fatalf("role: %v", err)
	}
	if _, err := g.clientset.RbacV1().RoleBindings(namespace).Create(ctx, binding, metav1.CreateOptions{}); err != nil {
		t.Fatalf("role binding: %v", err)
	}
}

// pushPrivateTag copies the public image to another tag of the private registry, so the node has to pull it.
func (g *gvisorCluster) pushPrivateTag(t *testing.T, jobName, destination string) {
	t.Helper()
	ctx := context.Background()
	script := "crane auth login " + liveRegistry + " -u " + liveRegistryUser + " -p " + liveRegistryPass +
		" && crane copy --insecure --platform linux/amd64 " + livePublicSourceRef + " " + destination
	backoff := int32(0)
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: jobName, Namespace: liveRegistryNS},
		Spec: batchv1.JobSpec{BackoffLimit: &backoff, Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
			HostNetwork: true, RestartPolicy: corev1.RestartPolicyNever,
			Containers: []corev1.Container{{Name: "crane", Image: liveCraneImage, Command: []string{"sh", "-c", script}}},
		}}},
	}
	if _, err := g.clientset.BatchV1().Jobs(liveRegistryNS).Create(ctx, job, metav1.CreateOptions{}); err != nil {
		t.Fatalf("push job: %v", err)
	}
	err := wait.PollUntilContextTimeout(ctx, 2*time.Second, 5*time.Minute, true, func(ctx context.Context) (bool, error) {
		got, err := g.clientset.BatchV1().Jobs(liveRegistryNS).Get(ctx, jobName, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		return got.Status.Succeeded > 0, nil
	})
	if err != nil {
		t.Fatalf("push %s: %v", destination, err)
	}
}

// spareWatch records the spare Jobs and pods the platform made.
type spareWatch struct {
	mu          sync.Mutex
	jobs        map[string]bool
	pulled      bool
	everRunning bool
}

func (g *gvisorCluster) watchSpare(t *testing.T, namespace string) *spareWatch {
	t.Helper()
	seen := &spareWatch{jobs: map[string]bool{}}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	jobs, err := g.clientset.BatchV1().Jobs(namespace).Watch(ctx, metav1.ListOptions{LabelSelector: prepareLabel})
	if err != nil {
		t.Fatal(err)
	}
	pods, err := g.clientset.CoreV1().Pods(namespace).Watch(ctx, metav1.ListOptions{LabelSelector: prepareLabel})
	if err != nil {
		t.Fatal(err)
	}
	go seen.recordJobs(jobs)
	go seen.recordPods(pods)
	return seen
}

func (s *spareWatch) recordJobs(watcher watch.Interface) {
	for event := range watcher.ResultChan() {
		if job, ok := event.Object.(*batchv1.Job); ok {
			s.mu.Lock()
			s.jobs[job.Name] = true
			s.mu.Unlock()
		}
	}
}

func (s *spareWatch) recordPods(watcher watch.Interface) {
	for event := range watcher.ResultChan() {
		pod, ok := event.Object.(*corev1.Pod)
		if !ok {
			continue
		}
		s.mu.Lock()
		for _, status := range pod.Status.ContainerStatuses {
			s.pulled = s.pulled || status.ImageID != ""
			s.everRunning = s.everRunning || status.State.Running != nil
		}
		s.mu.Unlock()
	}
}

func (s *spareWatch) assertSpareRanAndNeverStartedItsContainer(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		ok := len(s.jobs) > 0 && s.pulled
		s.mu.Unlock()
		if ok {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.jobs) != 1 || !s.jobs["prepare-dep-2"] {
		t.Errorf("the spare Job did not run: %v", s.jobs)
	}
	if !s.pulled {
		t.Error("the spare never reported the image on the node")
	}
	if s.everRunning {
		t.Error("the spare's container started: no code of the image may run in it")
	}
}

// assertOnePodMountsTheDisk: during the prepare the old pod is the only one on the claim.
func assertOnePodMountsTheDisk(t *testing.T, g *gvisorCluster, namespace string, app *apphost.App) {
	t.Helper()
	pods, err := g.clientset.CoreV1().Pods(namespace).List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	mounting := 0
	for _, pod := range pods.Items {
		for _, volume := range pod.Spec.Volumes {
			if volume.PersistentVolumeClaim != nil && pod.DeletionTimestamp == nil && pod.Status.Phase != corev1.PodSucceeded && pod.Status.Phase != corev1.PodFailed {
				mounting++
			}
		}
	}
	if mounting != 1 {
		t.Errorf("%d pods mount the disk of %s, want the old pod only", mounting, app.Name)
	}
}

func (g *gvisorCluster) assertOldPodGone(t *testing.T, namespace, name string) {
	t.Helper()
	err := wait.PollUntilContextTimeout(context.Background(), 2*time.Second, 2*time.Minute, true, func(ctx context.Context) (bool, error) {
		_, err := g.clientset.CoreV1().Pods(namespace).Get(ctx, name, metav1.GetOptions{})
		return apierrors.IsNotFound(err), nil
	})
	if err != nil {
		t.Fatalf("the old pod %s is still there after the switch", name)
	}
}

func assertNothingOfThePrepareLeft(t *testing.T, g *gvisorCluster, namespace string) {
	t.Helper()
	ctx := context.Background()
	jobs, _ := g.clientset.BatchV1().Jobs(namespace).List(ctx, metav1.ListOptions{LabelSelector: prepareLabel})
	secrets, _ := g.clientset.CoreV1().Secrets(namespace).List(ctx, metav1.ListOptions{})
	if len(jobs.Items) != 0 {
		t.Errorf("spare jobs left: %d", len(jobs.Items))
	}
	for _, secret := range secrets.Items {
		if strings.HasPrefix(secret.Name, preparePodPrefix) {
			t.Errorf("spare secret left: %s", secret.Name)
		}
	}
}
