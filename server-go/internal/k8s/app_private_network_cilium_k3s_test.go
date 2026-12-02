//go:build live

package k8s

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

const (
	netProject      = "org1-proj-neta"
	netOtherProject = "org2-proj-netb"
	netEdge         = "edge-controller"
	netPlatform     = "excalibase-platform"
	netAppImage     = testimages.NginxUnprivileged127
	netAppPort      = 8080
	netDBPort       = 5432
	// NATS serves HTTP monitoring on 8222 and its client protocol on 4222 (EXC-525).
	netQueueImage    = testimages.NATS210Alpine
	netQueueHTTPPort = 8222
	netQueueTCPPort  = 4222
	// An internal-only Redis: no HTTP port, no route (EXC-525).
	netCacheImage = testimages.Redis74Alpine
	netCachePort  = 6379
)

var netRoute = AppRouteOptions{Domain: "apps.test", IngressClass: "haproxy", IngressFromNamespace: netEdge}

func netApp(id, projectID, name string) *apphost.App {
	return &apphost.App{ID: id, ProjectID: projectID, Name: name, Image: netAppImage,
		Port: netAppPort, Replicas: 1, Tier: domain.Free, Status: apphost.StatusCreated}
}

// Run with: go test ./internal/k8s/ -tags=live -run TestK3sCiliumAppPrivateNetwork -v -count=1 -timeout 40m
func TestK3sCiliumAppPrivateNetwork(t *testing.T) {
	// On the production datapath (EXC-558): a service name is translated to the app pod before policy decides.
	lab := &egressLab{ctx: context.Background(), ciliumValues: productionCiliumValues}
	lab.startCiliumClusterWith(t, testcontainers.WithCmdArgs("--disable-kube-proxy"),
		testcontainers.WithFiles(gvisorFiles(t, gvisorPlatformSystrap)...))
	lab.createGVisorRuntimeClass(t)
	t.Setenv("POD_NAMESPACE", netPlatform)
	lab.createNamespaces(t, netEdge, netPlatform)
	lab.createProjectNamespaces(t, map[string]string{netProject: "org1", netOtherProject: "org2"})
	web := netApp("app-net-web", "proj-neta", "web")
	api := netApp("app-net-api", "proj-neta", "api")
	foreign := netApp("app-net-foreign", "proj-netb", "api")
	queue := netApp("app-net-queue", "proj-neta", "queue")
	queue.Image, queue.Port = netQueueImage, netQueueHTTPPort
	queue.InternalPorts = []apphost.InternalPort{{Port: netQueueTCPPort, Protocol: apphost.ProtocolTCP}}
	lab.deployNetApp(t, netProject, web)
	lab.deployNetApp(t, netProject, api)
	lab.deployNetApp(t, netProject, queue)
	cache := netApp("app-net-cache", "proj-neta", "cache")
	cache.Image, cache.Port, cache.Internal = netCacheImage, 0, true
	cache.InternalPorts = []apphost.InternalPort{{Port: netCachePort, Protocol: apphost.ProtocolTCP}}
	lab.deployNetApp(t, netProject, cache)
	lab.deployNetApp(t, netOtherProject, foreign)
	lab.startNetFencePods(t)
	runPod(lab.ctx, t, lab.cs, netEdge, "edge", nil, []string{"/bin/sleep", "3600"})
	queuePodIP := lab.appPodIP(t, netProject, queue)
	queueTCP := net.JoinHostPort(queuePodIP, strconv.Itoa(netQueueTCPPort))
	queueHTTP := net.JoinHostPort(queuePodIP, strconv.Itoa(netQueueHTTPPort))
	cacheTCP := net.JoinHostPort(lab.appPodIP(t, netProject, cache), strconv.Itoa(netCachePort))

	fromWeb := func(host string, port int) error { return lab.dialFromApp(netProject, web, host, port) }
	fromAPI := func(host string, port int) error { return lab.dialFromApp(netProject, api, host, port) }
	apiPod := net.JoinHostPort(lab.appPodIP(t, netProject, api), strconv.Itoa(netAppPort))
	foreignHost := "api." + netOtherProject + ".svc.cluster.local"

	t.Run("off by default: apps in one project cannot reach each other", func(t *testing.T) {
		refusedFor(t, "web to api by name", func() error { return fromWeb("api", appServicePort) })
		refusedFor(t, "api to web by name", func() error { return fromAPI("web", appServicePort) })
		refusedFor(t, "web to queue's internal TCP port", func() error { return fromWeb("queue", netQueueTCPPort) })
	})
	t.Run("an internal service has no route and the edge never reaches it", func(t *testing.T) {
		if _, err := lab.cs.NetworkingV1().Ingresses(netProject).Get(lab.ctx, AppObjectName(cache.Name), metav1.GetOptions{}); err == nil {
			t.Error("an internal service must have no Ingress")
		}
		refusedFor(t, "the edge to the internal Redis", func() error { return lab.agnhostConnect(netEdge, "edge", cacheTCP) })
		refusedFor(t, "web to cache:6379 with the network off", func() error { return fromWeb("cache", netCachePort) })
	})
	t.Run("the edge reaches the HTTP port and never an internal port", func(t *testing.T) {
		eventually(t, "the edge reaches queue's HTTP port", time.Minute, func() bool {
			return lab.agnhostConnect(netEdge, "edge", queueHTTP) == nil
		})
		refusedFor(t, "the edge to queue's internal port", func() error { return lab.agnhostConnect(netEdge, "edge", queueTCP) })
	})

	lab.setPrivateNetwork(t, true, netProject, netOtherProject)
	t.Run("on: apps reach each other by name on the HTTP port", func(t *testing.T) {
		eventually(t, "web reaches http://api", time.Minute, func() bool { return fromWeb("api", appServicePort) == nil })
		eventually(t, "api reaches http://web", time.Minute, func() bool { return fromAPI("web", appServicePort) == nil })
	})
	t.Run("on: apps reach an internal TCP port by name and speak its protocol", func(t *testing.T) {
		eventually(t, "web reaches queue:4222", time.Minute, func() bool { return fromWeb("queue", netQueueTCPPort) == nil })
		greeting, err := lab.readFromApp(netProject, web, "queue", netQueueTCPPort)
		if err != nil || !strings.HasPrefix(greeting, "INFO ") {
			t.Fatalf("queue:4222 must answer with the NATS greeting, got %q (%v)", greeting, err)
		}
	})
	t.Run("on: the web app reaches the internal Redis by name", func(t *testing.T) {
		eventually(t, "web reaches cache:6379", time.Minute, func() bool { return fromWeb("cache", netCachePort) == nil })
		reply, err := lab.pingRedisFromApp(netProject, web, "cache", netCachePort)
		if err != nil || !strings.HasPrefix(reply, "+PONG") {
			t.Fatalf("cache:6379 must answer PING with +PONG, got %q (%v)", reply, err)
		}
		refusedFor(t, "the edge to the internal Redis, network on", func() error { return lab.agnhostConnect(netEdge, "edge", cacheTCP) })
		refusedFor(t, "another project's pod to the internal Redis", func() error { return lab.agnhostConnect(netOtherProject, podIntruder, cacheTCP) })
	})
	t.Run("on: the internal port stays closed to everything else", func(t *testing.T) {
		refusedFor(t, "the edge to queue's internal port", func() error { return lab.agnhostConnect(netEdge, "edge", queueTCP) })
		lab.refusedFromNonApps(t, " to the internal port", queueTCP)
	})
	t.Run("on: nothing else gains access to the apps", func(t *testing.T) {
		refusedFor(t, "an app in another project, both switched on", func() error { return fromWeb(foreignHost, appServicePort) })
		lab.refusedFromNonApps(t, "", apiPod)
	})
	t.Run("on: the database still serves its project and the apps are still ready", func(t *testing.T) {
		dbAddr := net.JoinHostPort(podIP(lab.ctx, t, lab.cs, netProject, podDatabase), strconv.Itoa(netDBPort))
		eventually(t, "a project pod reaches the database", time.Minute, func() bool {
			return lab.agnhostConnect(netProject, podNeighbour, dbAddr) == nil
		})
		lab.expectNetAppsReady(t, netProject)
	})

	lab.setPrivateNetwork(t, false, netProject)
	t.Run("off again: the apps are closed to each other", func(t *testing.T) {
		refusedFor(t, "web to api by name", func() error { return fromWeb("api", appServicePort) })
		refusedFor(t, "web to queue's internal TCP port", func() error { return fromWeb("queue", netQueueTCPPort) })
	})
}

func (lab *egressLab) createNamespaces(t *testing.T, names ...string) {
	t.Helper()
	for _, ns := range names {
		if _, err := lab.cs.CoreV1().Namespaces().Create(lab.ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}, metav1.CreateOptions{}); err != nil {
			t.Fatalf("create namespace %s: %v", ns, err)
		}
	}
}

func (lab *egressLab) createProjectNamespaces(t *testing.T, orgByNamespace map[string]string) {
	t.Helper()
	for ns, org := range orgByNamespace {
		if err := lab.client.CreateProjectNamespace(lab.ctx, ns, org); err != nil {
			t.Fatalf("create project namespace %s: %v", ns, err)
		}
	}
}

func (lab *egressLab) setPrivateNetwork(t *testing.T, open bool, namespaces ...string) {
	t.Helper()
	for _, ns := range namespaces {
		if err := lab.client.SetAppPrivateNetwork(lab.ctx, ns, open); err != nil {
			t.Fatalf("set the private network to %v in %s: %v", open, ns, err)
		}
	}
}

// refusedFromNonApps: no pod that is not one of the project's apps reaches target.
func (lab *egressLab) refusedFromNonApps(t *testing.T, suffix, target string) {
	t.Helper()
	for _, probe := range []struct{ desc, ns, pod string }{
		{"another project's pod", netOtherProject, podIntruder},
		{"a non-app pod in the same project", netProject, podNeighbour},
		{"the project's database pod", netProject, podDatabase},
		{"the platform", netPlatform, podPlatform},
	} {
		refusedFor(t, probe.desc+suffix, func() error { return lab.agnhostConnect(probe.ns, probe.pod, target) })
	}
}

// pingRedisFromApp speaks the Redis protocol from inside the app's container.
func (lab *egressLab) pingRedisFromApp(namespace string, app *apphost.App, host string, port int) (string, error) {
	pod, err := lab.firstAppPod(namespace, app)
	if err != nil {
		return "", err
	}
	script := fmt.Sprintf("exec 3<>/dev/tcp/%s/%d; printf 'PING\\r\\n' >&3; read -t 3 line <&3; printf '%%s' \"$line\"", host, port)
	return lab.client.ExecInPod(lab.ctx, namespace, pod, app.Name, []string{"timeout", "5", "bash", "-c", script})
}

// readFromApp reads the first line a TCP service sends, from inside the app's container.
func (lab *egressLab) readFromApp(namespace string, app *apphost.App, host string, port int) (string, error) {
	pod, err := lab.firstAppPod(namespace, app)
	if err != nil {
		return "", err
	}
	script := fmt.Sprintf("exec 3<>/dev/tcp/%s/%d; read -t 3 line <&3; printf '%%s' \"$line\"", host, port)
	return lab.client.ExecInPod(lab.ctx, namespace, pod, app.Name, []string{"timeout", "5", "bash", "-c", script})
}

func (lab *egressLab) deployNetApp(t *testing.T, namespace string, app *apphost.App) {
	t.Helper()
	workload, err := RenderAppWorkload(namespace, app, nil, AppRenderOptions{TmpPercent: 25, RuntimeClass: gvisorRuntimeClass, Route: netRoute, DeployID: liveDeployID})
	if err != nil {
		t.Fatalf("render %s: %v", app.Name, err)
	}
	if err := lab.client.ApplyAppWorkload(lab.ctx, namespace, workload); err != nil {
		t.Fatalf("apply %s: %v", app.Name, err)
	}
	if err := lab.client.WaitForAppRollout(lab.ctx, namespace, AppObjectName(app.Name), liveDeployID, 5*time.Minute); err != nil {
		t.Fatalf("rollout %s: %v", app.Name, err)
	}
}

func (lab *egressLab) startNetFencePods(t *testing.T) {
	t.Helper()
	sleep := []string{"/bin/sleep", "3600"}
	runPod(lab.ctx, t, lab.cs, netOtherProject, podIntruder, nil, sleep)
	runPod(lab.ctx, t, lab.cs, netProject, podNeighbour, nil, sleep)
	runPod(lab.ctx, t, lab.cs, netPlatform, podPlatform, nil, sleep)
	runPod(lab.ctx, t, lab.cs, netProject, podDatabase,
		map[string]string{"cnpg.io/cluster": "proj-neta-postgres", "cnpg.io/podRole": "instance"},
		[]string{"/agnhost", "netexec", "--http-port=" + strconv.Itoa(netDBPort)})
}

// dialFromApp opens a TCP connection from inside the app's own container, so
// its egress fence and the target's ingress fence both decide.
func (lab *egressLab) dialFromApp(namespace string, app *apphost.App, host string, port int) error {
	pod, err := lab.firstAppPod(namespace, app)
	if err != nil {
		return err
	}
	script := fmt.Sprintf("exec 3<>/dev/tcp/%s/%d", host, port)
	_, err = lab.client.ExecInPod(lab.ctx, namespace, pod, app.Name, []string{"timeout", "4", "bash", "-c", script})
	return err
}

func (lab *egressLab) agnhostConnect(namespace, pod, target string) error {
	_, err := lab.client.ExecInPod(lab.ctx, namespace, pod, "main", []string{"/agnhost", "connect", "--timeout=3s", target})
	return err
}

func (lab *egressLab) firstAppPod(namespace string, app *apphost.App) (string, error) {
	pods, err := lab.cs.CoreV1().Pods(namespace).List(lab.ctx, metav1.ListOptions{LabelSelector: "excalibase.io/app=" + app.ID})
	if err != nil {
		return "", err
	}
	for _, pod := range pods.Items {
		if pod.DeletionTimestamp == nil && pod.Status.Phase == corev1.PodRunning {
			return pod.Name, nil
		}
	}
	return "", fmt.Errorf("no running pod for %s", app.Name)
}

func (lab *egressLab) appPodIP(t *testing.T, namespace string, app *apphost.App) string {
	t.Helper()
	name, err := lab.firstAppPod(namespace, app)
	if err != nil {
		t.Fatalf("%v", err)
	}
	return podIP(lab.ctx, t, lab.cs, namespace, name)
}

func (lab *egressLab) expectNetAppsReady(t *testing.T, namespace string) {
	t.Helper()
	pods, err := lab.cs.CoreV1().Pods(namespace).List(lab.ctx, metav1.ListOptions{LabelSelector: "excalibase.io/component=app"})
	if err != nil || len(pods.Items) == 0 {
		t.Fatalf("list app pods: %v (%d)", err, len(pods.Items))
	}
	for _, pod := range pods.Items {
		for _, condition := range pod.Status.Conditions {
			if condition.Type == corev1.PodReady && condition.Status != corev1.ConditionTrue {
				t.Errorf("app pod %s is not ready", pod.Name)
			}
		}
	}
}

// refusedFor waits for the fence to hold, then insists it keeps holding.
func refusedFor(t *testing.T, desc string, dial func() error) {
	t.Helper()
	eventually(t, desc+" is refused", time.Minute, func() bool { return dial() != nil })
	for range 3 {
		if err := dial(); err == nil {
			t.Errorf("%s: a connection got through", desc)
		} else if strings.Contains(err.Error(), "not found") {
			t.Errorf("%s: the probe itself failed, not the fence: %v", desc, err)
		}
	}
}
