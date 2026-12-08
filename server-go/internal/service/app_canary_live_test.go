//go:build live

package service

import (
	"fmt"
	"strconv"
	"strings"
	"sync"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerexec"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

const (
	// canaryLiveWindow is how long the share is measured: about 300 requests at blueGreenLiveInterval.
	canaryLiveWindow = 15 * time.Second
	// canaryLiveSlack is how far the observed share may sit from the one asked for: connections spread at random.
	canaryLiveSlack = 0.15
)

// canaryTally counts each version's answers and every failure while it runs.
type canaryTally struct {
	mu       sync.Mutex
	versions map[string]int
	failures []string
	done     chan struct{}
	wg       sync.WaitGroup
}

func (p *edgeProbe) tally() *canaryTally {
	tally := &canaryTally{versions: map[string]int{}, done: make(chan struct{})}
	ticker := time.NewTicker(blueGreenLiveInterval)
	tally.wg.Add(1)
	go func() {
		defer tally.wg.Done()
		defer ticker.Stop()
		for {
			select {
			case <-tally.done:
				return
			case at := <-ticker.C:
				tally.wg.Add(1)
				go func() {
					defer tally.wg.Done()
					answer := p.get()
					tally.mu.Lock()
					defer tally.mu.Unlock()
					if answer.err != nil {
						tally.failures = append(tally.failures, at.Format(time.RFC3339Nano)+": "+answer.err.Error())
						return
					}
					tally.versions[answer.version]++
				}()
			}
		}
	}()
	return tally
}

func (c *canaryTally) counts() map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string]int, len(c.versions))
	for version, count := range c.versions {
		out[version] = count
	}
	return out
}

func (c *canaryTally) stop() (map[string]int, []string) {
	close(c.done)
	c.wg.Wait()
	return c.versions, c.failures
}

// windowOf is what the load saw over the next window.
func windowOf(load *canaryTally, window time.Duration) map[string]int {
	before := load.counts()
	time.Sleep(window)
	seen := load.counts()
	for version, count := range before {
		seen[version] -= count
	}
	return seen
}

func waitForCanary(t *testing.T, deploys *fakeDeployStore, deployID string) *apphost.Deploy {
	t.Helper()
	var deploy *apphost.Deploy
	eventuallyLive(t, "deploy "+deployID+" runs as a canary", 7*time.Minute, func() bool {
		deploy = deploys.getByID(deployID)
		return deploy.Status != apphost.DeployStatusPending && deploy.Status != apphost.DeployStatusRolling
	})
	if deploy.Status != apphost.DeployStatusCanary {
		t.Fatalf("deploy %s: %q (%s), want canary", deployID, deploy.Status, deploy.FailureReason)
	}
	return deploy
}

// EXC-919: through the real edge a canary takes about its share, and a promote and an abort each move traffic
// without a failed request.
//
// Run with: go test ./internal/service/ -tags=live -run TestLiveCanaryShareThenPromoteAndAbort -v -count=1 -timeout 45m
func TestLiveCanaryShareThenPromoteAndAbort(t *testing.T) {
	lab := startAppLiveLab(t)
	app := lab.app(t, "proj-livecanary", "web", testimages.NginxUnprivileged127)
	// One copy serving: a canary of one copy takes half, the only share a Free app can be given.
	app.DeployStrategy = apphost.StrategyCanary
	svc, deploys, apps := lab.service(app)
	svc.SetFeatureFlags(features.NewStatic(features.AppBlueGreen, features.AppCanary))
	setImage := func(image string) {
		apps.mu.Lock()
		apps.apps[app.ProjectID+"/"+app.ID].Image = image
		apps.mu.Unlock()
	}

	first := lab.deploy(t, svc, app)
	lab.expectOutcome(t, deploys, first.ID, apphost.DeployStatusSucceeded, apphost.StatusRunning)
	probe := newEdgeProbe(t, lab, app)
	eventuallyLive(t, "v1 answers through the edge", 3*time.Minute, func() bool { return probe.get().version == blueGreenV1 })

	setImage(testimages.NginxUnprivileged128)
	load := probe.tally()
	second := waitForCanary(t, deploys, lab.deploy(t, svc, app).ID)
	opened := time.Now()
	eventuallyLive(t, "the canary answers through the edge", 3*time.Minute, func() bool { return probe.get().version == blueGreenV2 })
	t.Logf("the edge sent the canary its first request %s after it opened", time.Since(opened).Round(time.Second))
	// One stream of requests only: two streams ticking together would each be handed the same server by the
	// edge's round robin, and each would see one version.
	before := load.counts()
	time.Sleep(canaryLiveWindow)
	versions := load.counts()
	for version, count := range before {
		versions[version] -= count
	}
	total := versions[blueGreenV1] + versions[blueGreenV2]
	share := float64(versions[blueGreenV2]) / float64(max(total, 1))
	t.Logf("while the canary ran: %v, share %.2f", versions, share)
	if total < 100 || share < 0.5-canaryLiveSlack || share > 0.5+canaryLiveSlack {
		t.Errorf("the canary took %.2f of %d requests, want about 0.50", share, total)
		dumpCanaryRouting(t, lab, "org1-"+app.ProjectID)
	}

	current, err := svc.apps.Get(app.ProjectID, app.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.PromoteCanary(lab.ctx, app.ProjectID, app.ID, second.ID, current.Version); err != nil {
		t.Fatalf("promote: %v", err)
	}
	eventuallyLive(t, "the promote finishes", 7*time.Minute, func() bool {
		return deploys.getByID(second.ID).Status != apphost.DeployStatusCanary
	})
	lab.expectOutcome(t, deploys, second.ID, apphost.DeployStatusSucceeded, apphost.StatusRunning)
	time.Sleep(blueGreenSettle)
	promoted := windowOf(load, 5*time.Second)
	if promoted[blueGreenV1] > 0 || promoted[blueGreenV2] == 0 {
		t.Errorf("after the promote: %v, want only v2", promoted)
	}

	setImage(testimages.NginxUnprivileged127)
	third := waitForCanary(t, deploys, lab.deploy(t, svc, app).ID)
	time.Sleep(blueGreenSettle)
	if _, err := svc.AbortCanary(lab.ctx, app.ProjectID, app.ID, third.ID); err != nil {
		t.Fatalf("abort: %v", err)
	}
	time.Sleep(blueGreenSettle)
	aborted := windowOf(load, 5*time.Second)
	if aborted[blueGreenV1] > 0 || aborted[blueGreenV2] == 0 {
		t.Errorf("after the abort: %v, want only v2, the version promoted before", aborted)
	}

	all, failures := load.stop()
	t.Logf("%v across the canary, the promote and the abort; %d failed", all, len(failures))
	if len(failures) > 0 {
		t.Errorf("dropped %d requests; first: %s", len(failures), failures[0])
	}
}

// dumpCanaryRouting logs what decides where a request goes: the Services' selectors and annotations, the
// endpoints they hold, and the pods with their labels.
func dumpCanaryRouting(t *testing.T, lab *appLiveLab, namespace string) {
	t.Helper()
	services, _ := lab.cs.CoreV1().Services(namespace).List(lab.ctx, metav1.ListOptions{})
	for _, service := range services.Items {
		t.Logf("service %s selector %v annotations %v", service.Name, service.Spec.Selector, service.Annotations)
	}
	slices, _ := lab.cs.DiscoveryV1().EndpointSlices(namespace).List(lab.ctx, metav1.ListOptions{})
	for _, slice := range slices.Items {
		for _, endpoint := range slice.Endpoints {
			t.Logf("endpoint slice %s: %v ready=%v target=%v", slice.Name, endpoint.Addresses, endpoint.Conditions.Ready, endpoint.TargetRef)
		}
	}
	pods, _ := lab.cs.CoreV1().Pods(namespace).List(lab.ctx, metav1.ListOptions{})
	direct := ""
	for _, pod := range pods.Items {
		t.Logf("pod %s %s image %s", pod.Name, pod.Status.PodIP, pod.Spec.Containers[0].Image)
		direct += "echo pod " + pod.Status.PodIP + ": $(wget -qS -O /dev/null http://" + pod.Status.PodIP + ":8080/ 2>&1 | grep -i server); "
	}
	service, _ := lab.cs.CoreV1().Services(namespace).Get(lab.ctx, "web", metav1.GetOptions{})
	direct += "for i in $(seq 30); do wget -qS -O /dev/null http://" + service.Spec.ClusterIP + "/ 2>&1 | grep -i server; done | sort | uniq -c; "
	host, _ := appLiveRoute.Public().Hostname("web", strings.TrimPrefix(namespace, "org1-"))
	direct += "for i in $(seq 30); do wget -qS -O /dev/null --header \"Host: " + host + "\" http://127.0.0.1:8080/ 2>&1 | grep -i server; done | sort | uniq -c; "
	direct += "echo via nodeport; for i in $(seq 30); do wget -qS -O /dev/null --header \"Host: " + host + "\" http://" + lab.nodeIP + ":" + strconv.Itoa(appLiveNodePort) + "/ 2>&1 | grep -i server; done | sort | uniq -c; "
	probe := newEdgeProbe(t, lab, &apphost.App{Name: "web", ProjectID: strings.TrimPrefix(namespace, "org1-")})
	seen := map[string]int{}
	for range 30 {
		answer := probe.get()
		seen[answer.version+fmt.Sprint(answer.err)]++
	}
	t.Logf("probe from the test host to %s with Host %s: %v", probe.url, probe.host, seen)
	script := "pod=$(kubectl -n " + appLiveHAProxyNS + " get pods -o name | head -1); " +
		"kubectl -n " + appLiveHAProxyNS + " exec $pod -- sh -c '" + direct +
		"echo \"show stat\" | socat stdio unix-connect:/var/run/haproxy-runtime-api.sock 2>&1 | grep " + namespace + " | grep -v 127.0.0.1 | cut -d, -f1,2,5,8,18,37,38'"
	_, out, err := containerexec.Run(lab.ctx, lab.container, []string{"sh", "-c", script})
	t.Logf("haproxy (%v):\n%s", err, out)
	ingresses, _ := lab.cs.NetworkingV1().Ingresses(namespace).List(lab.ctx, metav1.ListOptions{})
	for _, ingress := range ingresses.Items {
		t.Logf("ingress %s annotations %v rules %+v", ingress.Name, ingress.Annotations, ingress.Spec.Rules)
	}
}
