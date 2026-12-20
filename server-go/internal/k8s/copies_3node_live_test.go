//go:build live3node

package k8s

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-904: copies on a real three-node cluster with the real CloudNativePG operator.
// Needs a k3d cluster with three nodes (k3d cluster create ha --agents 2) and the
// operator installed; KUBECONFIG names it and HA_AGENT_PREFIX the k3d node containers.
//
//	go test ./internal/k8s/ -tags=live3node -run TestLive3NodePostgresCopies -v -count=1 -timeout 40m

const (
	haNamespace = "ha-lab"
	haProject   = "hapg"
	haCluster   = haProject + postgresSuffix
)

// haDumpNamespace is the namespace a failed wait prints; the MySQL test sets it.
var haDumpNamespace string

func kubectlOut(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("kubectl", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("kubectl %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func kubectlTry(args ...string) (string, error) {
	out, err := exec.Command("kubectl", args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func haStatusInt(c *unstructured.Unstructured, fields ...string) int {
	v, _, _ := unstructured.NestedInt64(c.Object, fields...)
	return int(v)
}

func haWaitReady(t *testing.T, client *Client, want int, within time.Duration) {
	t.Helper()
	haEventually(t, fmt.Sprintf("%d instances ready", want), within, func() bool {
		c, err := client.GetCRD(context.Background(), CNPGClusterGVR, haNamespace, haCluster)
		return err == nil && haStatusInt(c, "status", "readyInstances") == want && haStatusInt(c, "spec", "instances") == want
	})
}

func haDurability(t *testing.T, client *Client) string {
	t.Helper()
	c, err := client.GetCRD(context.Background(), CNPGClusterGVR, haNamespace, haCluster)
	if err != nil {
		t.Fatal(err)
	}
	sync, _, _ := unstructured.NestedMap(c.Object, "spec", "postgresql", "synchronous")
	rule, _ := sync["dataDurability"].(string)
	return rule
}

func haChange(t *testing.T, client *Client, change func(*unstructured.Unstructured) *unstructured.Unstructured) {
	t.Helper()
	ctx := context.Background()
	for attempt := 0; attempt < 5; attempt++ {
		c, err := client.GetCRD(ctx, CNPGClusterGVR, haNamespace, haCluster)
		if err != nil {
			t.Fatal(err)
		}
		if err = client.UpdateCRD(ctx, CNPGClusterGVR, haNamespace, change(c)); err == nil {
			return
		}
		time.Sleep(time.Second)
	}
	t.Fatal("the change was not accepted")
}

const haWriter = `
export PGCONNECT_TIMEOUT=2
psql -qAt -c "create table if not exists w(n int, t timestamptz)" >/dev/null 2>&1
i=0
while true; do
  i=$((i+1))
  if psql -v ON_ERROR_STOP=1 -qAt -c "insert into w values ($i, now())" >/dev/null 2>&1; then echo "ok $i $(date +%s.%N)"; else echo "fail $i $(date +%s.%N)"; fi
  sleep 0.05
done
`

type writes struct{ ok, fail int }

func haStartWriter(t *testing.T) {
	t.Helper()
	manifest := fmt.Sprintf(`apiVersion: v1
kind: Pod
metadata: {name: writer, namespace: %s}
spec:
  nodeSelector: {kubernetes.io/hostname: %s}
  containers:
  - name: w
    image: ghcr.io/cloudnative-pg/postgresql:17@sha256:9f9286957d1030e0b5964804b557c635603a296d26c6212372f9d416ebb6f168
    command: ["bash","-c"]
    args: [%q]
    env:
    - {name: PGHOST, value: %s-rw}
    - {name: PGDATABASE, value: app}
    - {name: PGUSER, valueFrom: {secretKeyRef: {name: %s-app, key: username}}}
    - {name: PGPASSWORD, valueFrom: {secretKeyRef: {name: %s-app, key: password}}}
`, haNamespace, os.Getenv("HA_WRITER_NODE"), haWriter, haCluster, haCluster, haCluster)
	cmd := exec.Command("kubectl", "apply", "-f", "-")
	cmd.Stdin = strings.NewReader(manifest)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("writer: %v: %s", err, out)
	}
	haEventually(t, "writer running", 3*time.Minute, func() bool {
		out, _ := kubectlTry("-n", haNamespace, "get", "pod", "writer", "-o", "jsonpath={.status.phase}")
		return out == "Running"
	})
}

// haWrites counts the writer's outcomes between two unix times and the longest stretch with no success.
func haWrites(t *testing.T, from, to float64) (writes, float64) {
	t.Helper()
	log := kubectlOut(t, "-n", haNamespace, "logs", "writer", "--timestamps=false")
	var w writes
	var lastOK, longest float64
	for _, line := range strings.Split(log, "\n") {
		f := strings.Fields(line)
		if len(f) != 3 {
			continue
		}
		at, err := strconv.ParseFloat(f[2], 64)
		if err != nil || at < from || at > to {
			continue
		}
		if f[0] == "ok" {
			w.ok++
			if lastOK > 0 && at-lastOK > longest {
				longest = at - lastOK
			}
			lastOK = at
		} else {
			w.fail++
		}
	}
	return w, longest
}

func haNow() float64 { return float64(time.Now().UnixNano()) / 1e9 }

func TestLive3NodePostgresCopies(t *testing.T) {
	client, err := NewClientWith(ClientOptions{KubeconfigPath: os.Getenv("KUBECONFIG")})
	if err != nil {
		t.Fatal(err)
	}
	haSetUpOneCopy(t, client)
	haGrowToThree(t, client)
	haRaiseRuleLikeTheReconcile(t, client)
	node := haFailOverThePrimary(t)
	haShrinkToOne(t, client, node)
}

func haPrimary(t *testing.T) string {
	t.Helper()
	return kubectlOut(t, "-n", haNamespace, "get", "cluster", haCluster, "-o", "jsonpath={.status.currentPrimary}")
}

func haSetUpOneCopy(t *testing.T, client *Client) {
	t.Helper()
	haCreateOneCopy(t, client, true)
}

// haSetUpOneCopyOn creates the one copy without cordoning anything or starting a writer.
func haSetUpOneCopyOn(t *testing.T, client *Client) {
	t.Helper()
	haCreateOneCopy(t, client, false)
}

func haCreateOneCopy(t *testing.T, client *Client, withWriter bool) {
	t.Helper()
	tier, _ := config.GetTierConfig(domain.Standard)
	tier.Instances, tier.CPU, tier.Memory, tier.StorageSize = 1, "250m", "512Mi", "1Gi"
	cluster := BuildPostgreSQLCluster(PostgreSQLClusterOpts{
		Infra: domain.NewInfraNames(haProject), ProjectID: haProject, Namespace: haNamespace, Tier: tier, StorageClass: "local-path",
		ImageName: "ghcr.io/cloudnative-pg/postgresql:17@sha256:9f9286957d1030e0b5964804b557c635603a296d26c6212372f9d416ebb6f168", AllowPlaintext: true,
	})
	_, _ = kubectlTry("create", "namespace", haNamespace)
	// The first copy lands on an agent: the control-plane node must outlive the machine we stop.
	if withWriter {
		kubectlOut(t, "cordon", os.Getenv("HA_WRITER_NODE"))
	}
	if err := client.ApplyCRD(context.Background(), CNPGClusterGVR, haNamespace, cluster); err != nil {
		t.Fatalf("create the cluster: %v", err)
	}
	haWaitReady(t, client, 1, 6*time.Minute)
	if !withWriter {
		return
	}
	kubectlOut(t, "uncordon", os.Getenv("HA_WRITER_NODE"))
	haStartWriter(t)
	time.Sleep(10 * time.Second)
}

// haGrowToThree grows 1 -> 3 with writes going.
func haGrowToThree(t *testing.T, client *Client) {
	t.Helper()
	primaryBefore := haPrimary(t)
	start := haNow()
	haChange(t, client, func(c *unstructured.Unstructured) *unstructured.Unstructured { return WithCopies(c, 3) })
	if got := haDurability(t, client); got != "preferred" {
		t.Errorf("growing started at %q, want preferred", got)
	}
	haWaitReady(t, client, 3, 8*time.Minute)
	grown := haNow()
	w, gap := haWrites(t, start, grown)
	t.Logf("1->3: %d ok, %d failed, longest gap without a write %.1fs, took %.0fs; primary %s before, %s after", w.ok, w.fail, gap, grown-start, primaryBefore, haPrimary(t))
	if w.fail > 0 {
		t.Errorf("growing from 1 to 3 failed %d writes", w.fail)
	}
}

// haRaiseRuleLikeTheReconcile applies the reconcile's step: required once all three are ready, never before.
func haRaiseRuleLikeTheReconcile(t *testing.T, client *Client) {
	t.Helper()
	haChange(t, client, func(c *unstructured.Unstructured) *unstructured.Unstructured {
		raised, changed := RaiseSynchronousRule(c)
		if !changed {
			t.Error("RaiseSynchronousRule did nothing with all three ready")
		}
		return raised
	})
	if got := haDurability(t, client); got != "required" {
		t.Errorf("after the reconcile the rule is %q, want required", got)
	}
	raisedAt := haNow()
	haWaitHealthy(t, 3, 10*time.Minute)
	settled := haNow()
	w, gap := haWrites(t, raisedAt, settled)
	t.Logf("raise to required: cluster settled after %.0fs; %d ok, %d failed writes, longest gap %.1fs", settled-raisedAt, w.ok, w.fail, gap)
}

// haFailOverThePrimary stops the primary's machine, times the failover and returns the machine's name (still stopped).
func haFailOverThePrimary(t *testing.T) string {
	t.Helper()
	primary := haPrimary(t)
	node := kubectlOut(t, "-n", haNamespace, "get", "pod", primary, "-o", "jsonpath={.spec.nodeName}")
	if node == os.Getenv("HA_WRITER_NODE") {
		// The control-plane node must outlive the machine we stop: move the primary to an agent first.
		primary, node = haMovePrimaryOffTheServer(t)
	}
	t.Logf("primary %s on %s; stopping that machine", primary, node)
	if out, err := exec.Command("docker", "stop", "-t", "0", node).CombinedOutput(); err != nil {
		t.Fatalf("docker stop %s: %v: %s", node, err, out)
	}
	killed := haNow() // after docker returned: the stop itself takes a moment
	t.Cleanup(func() { _ = exec.Command("docker", "start", node).Run() })
	var promoted float64
	haEventually(t, "a new primary", 6*time.Minute, func() bool {
		now, err := kubectlTry("-n", haNamespace, "get", "cluster", haCluster, "-o", "jsonpath={.status.currentPrimary}")
		if err == nil && now != "" && now != primary {
			promoted = haNow()
			return true
		}
		return false
	})
	haEventually(t, "writes again", 6*time.Minute, func() bool {
		w, _ := haWrites(t, killed, haNow())
		return w.ok > 0
	})
	firstFail, firstOK := haFirstWriteOutcomes(kubectlOut(t, "-n", haNamespace, "logs", "writer"), killed)
	t.Logf("first write refused %.1fs after the stop", firstFail-killed)
	t.Logf("FAILOVER: machine stopped -> new primary reported %.1fs; -> first write accepted %.1fs", promoted-killed, firstOK-killed)
	return node
}

// haFirstWriteOutcomes reads the writer's log: when the first write after the stop failed, and the first to succeed after that.
func haFirstWriteOutcomes(log string, after float64) (firstFail, firstOK float64) {
	for _, line := range strings.Split(log, "\n") {
		f := strings.Fields(line)
		if len(f) != 3 {
			continue
		}
		at, _ := strconv.ParseFloat(f[2], 64)
		if at < after {
			continue
		}
		if f[0] == "fail" && firstFail == 0 {
			firstFail = at
		}
		if f[0] == "ok" && firstFail != 0 && firstOK == 0 {
			firstOK = at
		}
	}
	return firstFail, firstOK
}

// haShrinkToOne brings the stopped machine back, then goes 3 -> 1 with writes going.
func haShrinkToOne(t *testing.T, client *Client, node string) {
	t.Helper()
	if out, err := exec.Command("docker", "start", node).CombinedOutput(); err != nil {
		t.Fatalf("docker start %s: %v: %s", node, err, out)
	}
	haWaitReady(t, client, 3, 10*time.Minute)
	haWaitHealthy(t, 3, 10*time.Minute)
	start := haNow()
	t.Logf("primary before the shrink: %s", haPrimary(t))
	haChange(t, client, func(c *unstructured.Unstructured) *unstructured.Unstructured { return WithCopies(c, 1) })
	haWaitReady(t, client, 1, 8*time.Minute)
	shrunk := haNow()
	w, gap := haWrites(t, start, shrunk)
	rule := haDurability(t, client)
	t.Logf("primary after the shrink: %s", haPrimary(t))
	t.Logf("3->1: %d ok, %d failed, longest gap %.1fs, took %.0fs; rule now %q", w.ok, w.fail, gap, shrunk-start, rule)
	if rule != "" {
		t.Errorf("one copy keeps a replication rule %q", rule)
	}
}

func haEventually(t *testing.T, desc string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			ns := haNamespace
			if haDumpNamespace != "" {
				ns = haDumpNamespace
			}
			for _, args := range [][]string{{"-n", ns, "get", "pods", "-o", "wide"}, {"-n", ns, "get", "mysqlclusters,clusters", "-o", "yaml"}, {"-n", ns, "get", "events", "--sort-by=.lastTimestamp"}} {
				out, _ := kubectlTry(args...)
				if len(out) > 6000 {
					out = out[len(out)-6000:]
				}
				t.Logf("kubectl %s:\n%s", strings.Join(args, " "), out)
			}
			t.Fatalf("%s: not true after %s", desc, timeout)
		}
		time.Sleep(time.Second)
	}
}

// haMovePrimaryOffTheServer promotes a standby that runs on an agent and returns it and its machine.
func haMovePrimaryOffTheServer(t *testing.T) (string, string) {
	t.Helper()
	pods := strings.Fields(kubectlOut(t, "-n", haNamespace, "get", "pods", "-l", "cnpg.io/cluster="+haCluster, "-o", "jsonpath={range .items[*]}{.metadata.name}={.spec.nodeName} {end}"))
	for _, pod := range pods {
		name, node, _ := strings.Cut(pod, "=")
		if node == os.Getenv("HA_WRITER_NODE") || node == "" {
			continue
		}
		kubectlOut(t, "-n", haNamespace, "patch", "cluster", haCluster, "--type=merge", "--subresource=status", "-p", fmt.Sprintf(`{"status":{"targetPrimary":%q,"targetPrimaryTimestamp":%q}}`, name, time.Now().UTC().Format(time.RFC3339)))
		haEventually(t, "the primary moved to "+name, 5*time.Minute, func() bool {
			now, err := kubectlTry("-n", haNamespace, "get", "cluster", haCluster, "-o", "jsonpath={.status.currentPrimary}")
			return err == nil && now == name
		})
		time.Sleep(20 * time.Second)
		return name, node
	}
	t.Fatal("no standby runs on an agent")
	return "", ""
}

// haWaitHealthy waits until the operator calls the cluster healthy with that many instances ready, twice in a row.
func haWaitHealthy(t *testing.T, ready int, within time.Duration) {
	t.Helper()
	seen := 0
	haEventually(t, "a healthy cluster", within, func() bool {
		phase, _ := kubectlTry("-n", haNamespace, "get", "cluster", haCluster, "-o", "jsonpath={.status.phase}|{.status.readyInstances}")
		if phase == fmt.Sprintf("Cluster in healthy state|%d", ready) {
			seen++
		} else {
			seen = 0
		}
		return seen >= 5
	})
}

// kubectlApply applies a manifest read from stdin.
func kubectlApply(manifest string) (string, error) {
	cmd := exec.Command("kubectl", "apply", "-f", "-")
	cmd.Stdin = strings.NewReader(manifest)
	out, err := cmd.CombinedOutput()
	return string(out), err
}
