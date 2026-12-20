//go:build live3node

package k8s

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// EXC-1025: the one-per-server rule is now on a one-copy database. On an install with one
// schedulable node the database must still be created, restarted in place, paused and resumed.
// HA_ONE_NODE names the only node left schedulable (every other node is cordoned here).
//
//	go test ./internal/k8s/ -tags=live3node -run TestLiveOneNodeKeepsWorking -v -count=1 -timeout 20m
func TestLiveOneNodeKeepsWorking(t *testing.T) {
	only := os.Getenv("HA_ONE_NODE")
	if only == "" {
		t.Skip("HA_ONE_NODE names the one schedulable node")
	}
	client, err := NewClientWith(ClientOptions{KubeconfigPath: os.Getenv("KUBECONFIG")})
	if err != nil {
		t.Fatal(err)
	}
	nodes := strings.Fields(kubectlOut(t, "get", "nodes", "-o", "jsonpath={.items[*].metadata.name}"))
	for _, node := range nodes {
		if node != only {
			kubectlOut(t, "cordon", node)
			t.Cleanup(func() { _, _ = kubectlTry("uncordon", node) })
		}
	}
	haSetUpOneCopyOn(t, client)
	pod := haPrimary(t)
	t.Logf("created on one node; pod %s affinity: %s", pod, kubectlOut(t, "-n", haNamespace, "get", "pod", pod, "-o", "jsonpath={.spec.affinity.podAntiAffinity}"))
	kubectlOut(t, "-n", haNamespace, "exec", pod, "-c", "postgres", "--", "psql", "-U", "postgres", "-d", "app", "-qAt", "-c", "create table keep(n int); insert into keep values (1)")
	uid := kubectlOut(t, "-n", haNamespace, "get", "pod", pod, "-o", "jsonpath={.metadata.uid}")

	// A restart in place (a plan or image change rolls the only pod).
	haChange(t, client, func(c *unstructured.Unstructured) *unstructured.Unstructured {
		_ = unstructured.SetNestedField(c.Object, "640Mi", "spec", "resources", "limits", "memory")
		_ = unstructured.SetNestedField(c.Object, "640Mi", "spec", "resources", "requests", "memory")
		return c
	})
	haEventually(t, "the only pod replaced and ready", 5*time.Minute, func() bool {
		now, _ := kubectlTry("-n", haNamespace, "get", "pod", pod, "-o", "jsonpath={.metadata.uid}")
		ready, _ := kubectlTry("-n", haNamespace, "get", "cluster", haCluster, "-o", "jsonpath={.status.readyInstances}")
		return now != "" && now != uid && ready == "1"
	})
	t.Log("restart in place on one node: ok")

	// Pause and resume the way the platform does: CNPG hibernation.
	kubectlOut(t, "-n", haNamespace, "annotate", "cluster", haCluster, "cnpg.io/hibernation=on", "--overwrite")
	haEventually(t, "no pod while paused", 3*time.Minute, func() bool {
		out, _ := kubectlTry("-n", haNamespace, "get", "pods", "-l", "cnpg.io/cluster="+haCluster, "-o", "name")
		return out == ""
	})
	kubectlOut(t, "-n", haNamespace, "annotate", "cluster", haCluster, "cnpg.io/hibernation=off", "--overwrite")
	haEventually(t, "ready after resume", 5*time.Minute, func() bool {
		ready, _ := kubectlTry("-n", haNamespace, "get", "cluster", haCluster, "-o", "jsonpath={.status.readyInstances}")
		return ready == "1"
	})
	rows := kubectlOut(t, "-n", haNamespace, "exec", haPrimary(t), "-c", "postgres", "--", "psql", "-U", "postgres", "-d", "app", "-qAt", "-c", "select count(*) from keep")
	if rows != "1" {
		t.Errorf("data after pause/resume: %q rows, want 1", rows)
	}
	t.Log("pause and resume on one node: ok, data kept")
	_ = context.Background
}
