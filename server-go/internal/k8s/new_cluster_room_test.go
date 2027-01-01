package k8s

import (
	"context"
	"errors"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

type oneAtATime struct{ sync.Mutex }

func (o *oneAtATime) Reserve(_ context.Context, _ int64, _ string, allocate func() error) error {
	o.Lock()
	defer o.Unlock()
	return allocate()
}

func newDatabase(name string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "postgresql.cnpg.io/v1", "kind": "Cluster",
		"metadata": map[string]interface{}{"name": name, "namespace": "org-" + name},
		"spec": map[string]interface{}{"instances": int64(1),
			"storage": map[string]interface{}{"size": "30Gi", "storageClass": tenantClass}},
	}}
}

// EXC-1198: two creates both passed the early room check and both were applied into room for one. The check is
// made again while the storage budget is held, counting the databases written before it, and only those.
func TestOfTwoCreatesAtOnceOnlyWhatFitsIsApplied(t *testing.T) {
	c, _, _ := lvmRoomClient(tenantLVMClass())
	c.SetStorageReserver(&oneAtATime{})
	building := func(name string) AskedDisk {
		disk := askedDisk("org-"+name, name, 1, 30)
		disk.Building = true
		return disk
	}
	recorded(c, building("a"), building("b"))
	seedLVMNodes(t, c, lvmNode("node-a", vgOf("50Gi", "50Gi")))
	servers(t, c, server("node-a", corev1.NodeSpec{}))

	var wait sync.WaitGroup
	results := make([]error, 2)
	for i, name := range []string{"a", "b"} {
		wait.Go(func() {
			results[i] = c.applyClusterWithinBudget(ForNewDatabase(context.Background()), "org-"+name, newDatabase(name))
		})
	}
	wait.Wait()
	refused := 0
	for _, err := range results {
		switch {
		case errors.Is(err, ErrNoVolumeRoom):
			refused++
		case err != nil:
			t.Fatal(err)
		}
	}
	if refused != 1 {
		t.Fatalf("results %v: want one applied and one refused", results)
	}
}

// A database that is put back after its cluster was removed is never refused for room: refusing it then would
// leave the customer with no database at all.
func TestAPutBackClusterIsNotRefusedForRoom(t *testing.T) {
	c, _, _ := lvmRoomClient(tenantLVMClass())
	c.SetStorageReserver(&oneAtATime{})
	recorded(c)
	seedLVMNodes(t, c, lvmNode("node-a", vgOf("50Gi", "1Gi")))
	servers(t, c, server("node-a", corev1.NodeSpec{}))

	if err := c.applyClusterWithinBudget(context.Background(), "org-a", newDatabase("a")); err != nil {
		t.Fatalf("a cluster put back: %v", err)
	}
}
