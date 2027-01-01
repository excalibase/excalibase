package k8s

import (
	"context"
	"maps"
	"testing"
)

func TestClaimNodesAreWhereTheVolumesAre(t *testing.T) {
	pvc := claim("p1-postgres-1", "ns", "p1-postgres", "csi")
	pvc.Annotations = map[string]string{selectedNodeAnnotation: "node-a"}
	other := claim("other-1", "ns", "other", "csi")
	other.Annotations = map[string]string{selectedNodeAnnotation: "node-b"}
	got, err := newFakeClient(pvc, other, claim("p1-postgres-2", "ns", "p1-postgres", "csi")).ClaimNodes(context.Background(), "ns", "p1-postgres")
	if err != nil || !maps.Equal(got, map[string]bool{"node-a": true}) {
		t.Fatalf("nodes = %v, %v; want node-a", got, err)
	}
}
