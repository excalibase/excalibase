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

// EXC-1025: growing 1 -> 3 must not replace the running primary. Same k3d setup as
// TestLive3NodePostgresCopies. HA_LEGACY=1 strips the spread from the new cluster, the
// way a cluster made before the fix looks.
//
//	go test ./internal/k8s/ -tags=live3node -run TestLive3NodeGrowKeepsThePrimary -v -count=1 -timeout 30m
func TestLive3NodeGrowKeepsThePrimary(t *testing.T) {
	client, err := NewClientWith(ClientOptions{KubeconfigPath: os.Getenv("KUBECONFIG")})
	if err != nil {
		t.Fatal(err)
	}
	haSetUpOneCopy(t, client)
	if os.Getenv("HA_LEGACY") == "1" {
		haChange(t, client, func(c *unstructured.Unstructured) *unstructured.Unstructured {
			unstructured.RemoveNestedField(c.Object, "spec", "affinity")
			return c
		})
		time.Sleep(20 * time.Second)
		haWaitHealthy(t, 1, 5*time.Minute)
	}
	legacy := os.Getenv("HA_LEGACY") == "1"
	// A legacy cluster is expected to replace its primary once, on its first growth only.
	haPhase(t, client, "grow 1->3", 3, !legacy, func(c *unstructured.Unstructured) *unstructured.Unstructured { return WithCopies(c, 3) })
	haPhase(t, client, "raise rule to required", 3, !legacy, func(c *unstructured.Unstructured) *unstructured.Unstructured {
		raised, _ := RaiseSynchronousRule(c)
		return raised
	})
	haPhase(t, client, "shrink 3->1", 1, false, func(c *unstructured.Unstructured) *unstructured.Unstructured { return WithCopies(c, 1) })
	haPhase(t, client, "grow again 1->3", 3, true, func(c *unstructured.Unstructured) *unstructured.Unstructured { return WithCopies(c, 3) })
	haNoCommittedWriteLost(t)
	_ = context.Background
}

// haPhase makes one change with the writer going, logs the gap and whether the primary's
// pod was replaced, and, when keepsPrimary, fails if it was or the gap is above 3 s.
func haPhase(t *testing.T, client *Client, name string, ready int, keepsPrimary bool, change func(*unstructured.Unstructured) *unstructured.Unstructured) {
	t.Helper()
	primary := haPrimary(t)
	uidBefore := kubectlOut(t, "-n", haNamespace, "get", "pod", primary, "-o", "jsonpath={.metadata.uid}")
	start := haNow()
	haChange(t, client, change)
	haWaitReady(t, client, ready, 8*time.Minute)
	haWaitHealthy(t, ready, 5*time.Minute)
	end := haNow()
	w, gap := haWrites(t, start, end)
	uidAfter, _ := kubectlTry("-n", haNamespace, "get", "pod", primary, "-o", "jsonpath={.metadata.uid}")
	t.Logf("PHASE %s legacy=%q: %d ok, %d failed, longest gap %.2fs, took %.0fs; primary %s -> %s; same pod: %v",
		name, os.Getenv("HA_LEGACY"), w.ok, w.fail, gap, end-start, primary, haPrimary(t), uidBefore == uidAfter)
	if keepsPrimary && (uidBefore != uidAfter || gap > 3) {
		t.Errorf("%s replaced the primary pod (same pod: %v) with a %.2fs gap in writes", name, uidBefore == uidAfter, gap)
	}
}

// haNoCommittedWriteLost checks every insert the writer saw succeed is in the table of the current primary.
func haNoCommittedWriteLost(t *testing.T) {
	t.Helper()
	log := kubectlOut(t, "-n", haNamespace, "logs", "writer")
	acked := map[string]bool{}
	for _, line := range strings.Split(log, "\n") {
		if f := strings.Fields(line); len(f) == 3 && f[0] == "ok" {
			acked[f[1]] = true
		}
	}
	rows := kubectlOut(t, "-n", haNamespace, "exec", haPrimary(t), "-c", "postgres", "--", "psql", "-U", "postgres", "-d", "app", "-qAt", "-c", "select n from w")
	have := map[string]bool{}
	for _, n := range strings.Fields(rows) {
		have[n] = true
	}
	lost := 0
	for n := range acked {
		if !have[n] {
			lost++
		}
	}
	t.Logf("LOST WRITES: %d of %d acknowledged inserts are missing from the primary (%d rows there)", lost, len(acked), len(have))
	if lost > 0 {
		t.Errorf("%d committed writes lost", lost)
	}
}
