//go:build live

package k8s

import (
	"context"
	"net"
	"strconv"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// EXC-946 on real Cilium: project A has its first database beside its apps (a legacy namespace, labelled
// with its container by the relabel path) and a second database in a namespace of its own; project B has
// the same. A's apps reach A's databases only, nothing of B reaches A's second database or is reached from
// it, sibling databases never reach each other, and the denied private ranges (which hold every pod
// address here) do not cut an app off from its own databases.
//
// Run with: go test ./internal/k8s/ -tags=live -run TestK3sCiliumContainerDatabaseFence -v -count=1 -timeout 25m
func TestK3sCiliumContainerDatabaseFence(t *testing.T) {
	lab := &egressLab{ctx: context.Background()}
	lab.startCiliumCluster(t)
	fence := newContainerFenceLab(t, lab)
	checks := fence.checks()
	for _, check := range checks {
		if check.control {
			eventually(t, "before the fence: "+check.name, 90*time.Second, func() bool { return fence.connect(check.from, check.addr) == nil })
		}
	}
	fence.applyFences(t)
	for _, check := range checks {
		t.Run(check.name, func(t *testing.T) {
			eventually(t, check.name, 60*time.Second, func() bool {
				return (fence.connect(check.from, check.addr) == nil) == check.reachable
			})
		})
	}
}

const (
	fenceOrg        = "org1"
	fenceContainerA = "prj-aaaaaaaaaaaa"
	fenceContainerB = "prj-bbbbbbbbbbbb"
	fenceAppsA      = "org1-proj-a"
	fenceDB2A       = "org1-proj-a2"
	fenceAppsB      = "org1-proj-b"
	fenceDB2B       = "org1-proj-b2"
	// fenceOpenB is a namespace of container B that nothing fences, so only an app's egress can refuse it.
	fenceOpenB     = "org1-proj-b3"
	fenceAppPort   = 8080
	fenceOtherPort = 8081
)

// fencePod is a pod of the lab, by namespace and name.
type fencePod struct{ namespace, name string }

type fenceCheck struct {
	name      string
	from      fencePod
	addr      string
	reachable bool
	// control: reachable before the fence, so a refusal after it is the fence's doing.
	control bool
}

type containerFenceLab struct {
	lab  *egressLab
	ips  map[fencePod]string
	apps map[fencePod]*apphost.App
}

var (
	appA     = fencePod{fenceAppsA, "app-a"}
	appANoDB = fencePod{fenceAppsA, "app-a-nodb"}
	previewA = fencePod{fenceAppsA, "preview-a"}
	db1A     = fencePod{fenceAppsA, "db1-a"}
	db2A     = fencePod{fenceDB2A, "db2-a"}
	mysqlA   = fencePod{fenceDB2A, "mysql-a"}
	notDB2A  = fencePod{fenceDB2A, "not-a-db"}
	appB     = fencePod{fenceAppsB, "app-b"}
	db2B     = fencePod{fenceDB2B, "db2-b"}
	// rogueB is an app of B whose egress fence is missing, so only A's ingress fence can refuse it.
	rogueB    = fencePod{fenceAppsB, "rogue-b"}
	openDBB   = fencePod{fenceOpenB, "open-db-b"}
	fenceApps = []fencePod{appA, appANoDB, previewA, appB}
)

// newContainerFenceLab makes the four namespaces with their labels but no policy yet, and starts every pod.
func newContainerFenceLab(t *testing.T, lab *egressLab) *containerFenceLab {
	t.Helper()
	f := &containerFenceLab{lab: lab, ips: map[fencePod]string{}, apps: map[fencePod]*apphost.App{}}
	legacy, err := ProjectNamespaceLabels(fenceOrg)
	if err != nil {
		t.Fatal(err)
	}
	f.createNamespace(t, fenceAppsA, legacy)
	for namespace, container := range map[string]string{fenceDB2A: fenceContainerA, fenceAppsB: fenceContainerB, fenceDB2B: fenceContainerB, fenceOpenB: fenceContainerB} {
		labels, err := containerNamespaceLabels(fenceOrg, container)
		if err != nil {
			t.Fatal(err)
		}
		f.createNamespace(t, namespace, labels)
	}
	cnpg := databasePodLabels()
	f.run(t, db1A, cnpg, postgresPortNumber)
	f.run(t, db2A, cnpg, postgresPortNumber, 10260, fenceOtherPort)
	f.run(t, mysqlA, mysqlPodLabels(), mysqlPortNumber)
	f.run(t, notDB2A, nil, postgresPortNumber)
	f.run(t, db2B, cnpg, postgresPortNumber)
	f.run(t, openDBB, cnpg, postgresPortNumber)
	f.startApps(t)
	return f
}

func (f *containerFenceLab) startApps(t *testing.T) {
	t.Helper()
	withDB := func(id, project string) *apphost.App {
		app := egressApp(id, "web"+id)
		app.ProjectID = project
		app.Env = []apphost.EnvVar{{Name: "DATABASE_URL", Kind: apphost.KindReference, Reference: &apphost.ReferenceTarget{
			SourceKind: apphost.SourceDatabase, SourceName: project, Variable: "DATABASE_URL",
		}}}
		return app
	}
	preview := withDB("apppreview", "proja")
	preview.Name, preview.PreviewOf = "pv-aaaaaaaaaaaaaaaaaaaaaaaaaa", "appa"
	f.apps[appA] = withDB("appa", "proja")
	f.apps[appANoDB] = egressApp("appnodb", "webnodb")
	f.apps[previewA] = preview
	f.apps[appB] = withDB("appb", "projb")
	for _, pod := range fenceApps {
		f.run(t, pod, appLabels(f.apps[pod]), fenceAppPort)
	}
	f.run(t, rogueB, appLabels(withDB("approgue", "projb")), fenceAppPort)
}

func (f *containerFenceLab) createNamespace(t *testing.T, name string, labels map[string]string) {
	t.Helper()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels}}
	if _, err := f.lab.cs.CoreV1().Namespaces().Create(f.lab.ctx, ns, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create namespace %s: %v", name, err)
	}
}

// run starts a pod that listens on every port, the first container named main.
func (f *containerFenceLab) run(t *testing.T, pod fencePod, labels map[string]string, ports ...int) {
	t.Helper()
	containers := make([]corev1.Container, 0, len(ports))
	for i, port := range ports {
		name := "main"
		if i > 0 {
			name = "port" + strconv.Itoa(port)
		}
		containers = append(containers, corev1.Container{Name: name, Image: agnhostImage,
			Command: []string{"/agnhost", "netexec", "--http-port=" + strconv.Itoa(port), "--udp-port=-1"}})
	}
	object := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: pod.name, Namespace: pod.namespace, Labels: labels},
		Spec:       corev1.PodSpec{Containers: containers, RestartPolicy: corev1.RestartPolicyNever},
	}
	if _, err := f.lab.cs.CoreV1().Pods(pod.namespace).Create(f.lab.ctx, object, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create pod %s/%s: %v", pod.namespace, pod.name, err)
	}
	eventually(t, "pod "+pod.name+" ready", 3*time.Minute, func() bool {
		got, err := f.lab.cs.CoreV1().Pods(pod.namespace).Get(f.lab.ctx, pod.name, metav1.GetOptions{})
		if err != nil || got.Status.Phase != corev1.PodRunning || got.Status.PodIP == "" {
			return false
		}
		for _, status := range got.Status.ContainerStatuses {
			if !status.Ready {
				return false
			}
		}
		f.ips[pod] = got.Status.PodIP
		return true
	})
}

func (f *containerFenceLab) addr(pod fencePod, port int) string {
	return net.JoinHostPort(f.ips[pod], strconv.Itoa(port))
}

// applyFences fences the lab through the code paths provisioning and a deploy use: the legacy namespace
// is relabelled, every namespace gets its default deny and isolation, each database namespace its
// own-apps ingress, and each app the egress policy it renders with its container.
func (f *containerFenceLab) applyFences(t *testing.T) {
	t.Helper()
	c, ctx := f.lab.client, f.lab.ctx
	if err := c.LabelContainerNamespace(ctx, fenceAppsA, fenceOrg, fenceContainerA); err != nil {
		t.Fatalf("relabel the legacy namespace: %v", err)
	}
	for _, namespace := range []string{fenceAppsA, fenceDB2A, fenceAppsB, fenceDB2B} {
		if err := c.ensureNamespaceIsolationPolicy(ctx, namespace); err != nil {
			t.Fatalf("isolate %s: %v", namespace, err)
		}
	}
	for namespace, container := range map[string]string{fenceDB2A: fenceContainerA, fenceDB2B: fenceContainerB} {
		if err := c.ensureDatabaseOwnAppsPolicies(ctx, namespace, container); err != nil {
			t.Fatalf("database fence of %s: %v", namespace, err)
		}
	}
	for _, pod := range fenceApps {
		container := fenceContainerA
		if pod.namespace == fenceAppsB {
			container = fenceContainerB
		}
		options := AppRenderOptions{TmpPercent: 25, RuntimeClass: gvisorRuntimeClass, Route: liveRoute, EnvRevision: "1",
			DeployID: liveDeployID, ContainerID: container}
		workload, err := RenderAppWorkload(pod.namespace, f.apps[pod], &fakeResolver{namespace: pod.namespace}, options)
		if err != nil {
			t.Fatalf("render %s: %v", pod.name, err)
		}
		if err := c.applyAppPolicy(ctx, pod.namespace, workload.EgressPolicy, "egress"); err != nil {
			t.Fatalf("apply the egress of %s: %v", pod.name, err)
		}
	}
	if _, private, _ := net.ParseCIDR("10.0.0.0/8"); !private.Contains(net.ParseIP(f.ips[db2A])) {
		t.Fatalf("the second database %s must sit in a denied range, or reaching it proves nothing about the deny", f.ips[db2A])
	}
}

func (f *containerFenceLab) connect(from fencePod, addr string) error {
	_, err := f.lab.client.ExecInPod(f.lab.ctx, from.namespace, from.name, "main", []string{"/agnhost", "connect", "--timeout=3s", addr})
	return err
}

func (f *containerFenceLab) checks() []fenceCheck {
	reach := func(name string, from fencePod, addr string) fenceCheck {
		return fenceCheck{name: name, from: from, addr: addr, reachable: true}
	}
	refuse := func(name string, from fencePod, addr string) fenceCheck {
		return fenceCheck{name: name, from: from, addr: addr, control: true}
	}
	return []fenceCheck{
		reach("A's app reaches A's second database through the denied ranges", appA, f.addr(db2A, postgresPortNumber)),
		reach("A's app reaches the DocumentDB gateway of A's second database", appA, f.addr(db2A, 10260)),
		reach("A's app reaches A's MySQL in the second namespace", appA, f.addr(mysqlA, mysqlPortNumber)),
		reach("A's app still reaches its first database after the relabel", appA, f.addr(db1A, postgresPortNumber)),
		reach("B's app reaches B's second database", appB, f.addr(db2B, postgresPortNumber)),
		refuse("A's app is refused another port of A's second database", appA, f.addr(db2A, fenceOtherPort)),
		refuse("A's app is refused a pod of the second namespace that is not a database", appA, f.addr(notDB2A, postgresPortNumber)),
		refuse("A's app is refused B's second database", appA, f.addr(db2B, postgresPortNumber)),
		refuse("A's app that uses no database is refused A's second database", appANoDB, f.addr(db2A, postgresPortNumber)),
		refuse("A's preview is refused A's second database", previewA, f.addr(db2A, postgresPortNumber)),
		refuse("B's app is refused A's second database", appB, f.addr(db2A, postgresPortNumber)),
		refuse("B's app is refused A's DocumentDB gateway", appB, f.addr(db2A, 10260)),
		refuse("B's app is refused A's first database", appB, f.addr(db1A, postgresPortNumber)),
		refuse("B's second database is refused A's second database", db2B, f.addr(db2A, postgresPortNumber)),
		refuse("A's second database is refused B's second database", db2A, f.addr(db2B, postgresPortNumber)),
		refuse("A's second database is refused B's app", db2A, f.addr(appB, fenceAppPort)),
		refuse("A's second database is refused A's own app", db2A, f.addr(appA, fenceAppPort)),
		refuse("A's second database is refused A's first database", db2A, f.addr(db1A, postgresPortNumber)),
		refuse("A's first database is refused A's second database", db1A, f.addr(db2A, postgresPortNumber)),
		reach("B's unfenced app reaches B's second database", rogueB, f.addr(db2B, postgresPortNumber)),
		refuse("A's ingress fence alone refuses B's unfenced app", rogueB, f.addr(db2A, postgresPortNumber)),
		reach("B's app reaches a database of its container nothing fences", appB, f.addr(openDBB, postgresPortNumber)),
		refuse("A's egress fence alone refuses a database of B nothing fences", appA, f.addr(openDBB, postgresPortNumber)),
	}
}
