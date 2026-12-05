package k8s

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestEnsurePublicDBServiceRendersTheBansAsACiliumDenyList(t *testing.T) {
	c := newFakeClient(cnpgReadWriteService())
	ctx := context.Background()
	spec := dbEndpointSpec()
	spec.SourceRanges = []string{"198.51.100.7/32"}
	spec.DenySourceRanges = true
	spec.NoNodePorts = true
	if err := c.EnsurePublicDBService(ctx, dbEndpointNS, spec); err != nil {
		t.Fatalf("EnsurePublicDBService: %v", err)
	}
	svc, _ := c.clientset.CoreV1().Services(dbEndpointNS).Get(ctx, dbEndpointSvcName, metav1.GetOptions{})
	if got := svc.Annotations["service.cilium.io/src-ranges-policy"]; got != "deny" {
		t.Fatalf("src-ranges-policy = %q, want deny", got)
	}
	if svc.Annotations[metalLBSharedIPAnnotation] != spec.SharedIPKey {
		t.Fatalf("the shared IP annotation was lost: %v", svc.Annotations)
	}
	deny, err := c.PublicDBServiceSourceDeny(ctx, dbEndpointNS, dbEndpointSvcName)
	if err != nil || !deny {
		t.Fatalf("read back deny = %v, %v", deny, err)
	}
}

func TestEnsurePublicDBServiceWithoutBansCarriesNoDenyAnnotation(t *testing.T) {
	c := newFakeClient(cnpgReadWriteService())
	ctx := context.Background()
	spec := dbEndpointSpec()
	spec.SourceRanges = []string{"198.51.100.7/32"}
	if err := c.EnsurePublicDBService(ctx, dbEndpointNS, spec); err != nil {
		t.Fatalf("EnsurePublicDBService: %v", err)
	}
	svc, _ := c.clientset.CoreV1().Services(dbEndpointNS).Get(ctx, dbEndpointSvcName, metav1.GetOptions{})
	if _, found := svc.Annotations["service.cilium.io/src-ranges-policy"]; found {
		t.Fatalf("an allow list must not carry the deny annotation: %v", svc.Annotations)
	}
}

// The update path copies chosen fields; dropping the last ban must take the
// annotation with it, or the next allow list would be read as a deny list.
func TestEnsurePublicDBServiceRemovesTheDenyAnnotationWhenTheLastBanGoes(t *testing.T) {
	c := newFakeClient(cnpgReadWriteService())
	ctx := context.Background()
	spec := dbEndpointSpec()
	spec.SourceRanges, spec.DenySourceRanges, spec.NoNodePorts = []string{"198.51.100.7/32"}, true, true
	if err := c.EnsurePublicDBService(ctx, dbEndpointNS, spec); err != nil {
		t.Fatalf("create: %v", err)
	}
	spec.SourceRanges, spec.DenySourceRanges = nil, false
	if err := c.EnsurePublicDBService(ctx, dbEndpointNS, spec); err != nil {
		t.Fatalf("lift: %v", err)
	}
	svc, _ := c.clientset.CoreV1().Services(dbEndpointNS).Get(ctx, dbEndpointSvcName, metav1.GetOptions{})
	if _, found := svc.Annotations["service.cilium.io/src-ranges-policy"]; found || len(svc.Spec.LoadBalancerSourceRanges) != 0 {
		t.Fatalf("annotations %v, ranges %v: want neither", svc.Annotations, svc.Spec.LoadBalancerSourceRanges)
	}
	if deny, _ := c.PublicDBServiceSourceDeny(ctx, dbEndpointNS, dbEndpointSvcName); deny {
		t.Fatal("read back still says deny")
	}
}

func TestPublicDBServiceSourceDenyOfAMissingServiceIsAnError(t *testing.T) {
	c := newFakeClient()
	if _, err := c.PublicDBServiceSourceDeny(context.Background(), dbEndpointNS, dbEndpointSvcName); err == nil {
		t.Fatal("a missing Service has no policy to confirm")
	}
}

func TestADenyListWithNoRangesIsRefused(t *testing.T) {
	c := newFakeClient(cnpgReadWriteService())
	spec := dbEndpointSpec()
	spec.DenySourceRanges = true
	if err := c.EnsurePublicDBService(context.Background(), dbEndpointNS, spec); err == nil {
		t.Fatal("a deny annotation with no ranges is meaningless and must not be rendered")
	}
}
