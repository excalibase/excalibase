package k8s

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestEnsurePublicDBServiceWithoutAPoolRendersNoPoolAnnotation(t *testing.T) {
	c := newFakeClient(cnpgReadWriteService())
	ctx := context.Background()
	if err := c.EnsurePublicDBService(ctx, dbEndpointNS, dbEndpointSpec()); err != nil {
		t.Fatalf("EnsurePublicDBService: %v", err)
	}
	svc, _ := c.clientset.CoreV1().Services(dbEndpointNS).Get(ctx, dbEndpointSvcName, metav1.GetOptions{})
	if len(svc.Annotations) != 1 {
		t.Fatalf("annotations = %v, want only the sharing key", svc.Annotations)
	}
}

func TestEnsurePublicDBServiceNamesThePoolAndItsOwnSharingKey(t *testing.T) {
	c := newFakeClient(cnpgReadWriteService())
	ctx := context.Background()
	if err := c.EnsurePublicDBService(ctx, dbEndpointNS, dbEndpointSpec()); err != nil {
		t.Fatalf("EnsurePublicDBService: %v", err)
	}
	moved := dbEndpointSpec()
	moved.AddressPool, moved.SharedIPKey = "excalibase-db-quarantine", "excalibase-db-edge-quarantine"
	if err := c.EnsurePublicDBService(ctx, dbEndpointNS, moved); err != nil {
		t.Fatalf("EnsurePublicDBService (moved): %v", err)
	}
	svc, _ := c.clientset.CoreV1().Services(dbEndpointNS).Get(ctx, dbEndpointSvcName, metav1.GetOptions{})
	if got := svc.Annotations[metalLBAddressPoolAnnotation]; got != "excalibase-db-quarantine" {
		t.Fatalf("pool annotation = %q", got)
	}
	if got := svc.Annotations[metalLBSharedIPAnnotation]; got != "excalibase-db-edge-quarantine" {
		t.Fatalf("sharing annotation = %q", got)
	}

	if err := c.EnsurePublicDBService(ctx, dbEndpointNS, dbEndpointSpec()); err != nil {
		t.Fatalf("EnsurePublicDBService (back): %v", err)
	}
	svc, _ = c.clientset.CoreV1().Services(dbEndpointNS).Get(ctx, dbEndpointSvcName, metav1.GetOptions{})
	if _, still := svc.Annotations[metalLBAddressPoolAnnotation]; still {
		t.Fatalf("moving back must drop the pool annotation, got %v", svc.Annotations)
	}
}

func TestPublicDBServiceAddressReadsTheAssignedIngress(t *testing.T) {
	assigned := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: dbEndpointSvcName, Namespace: dbEndpointNS},
		Status: corev1.ServiceStatus{LoadBalancer: corev1.LoadBalancerStatus{
			Ingress: []corev1.LoadBalancerIngress{{IP: "203.0.113.20"}},
		}},
	}
	c := newFakeClient(assigned)
	got, err := c.PublicDBServiceAddress(context.Background(), dbEndpointNS, dbEndpointSvcName)
	if err != nil || got != "203.0.113.20" {
		t.Fatalf("address = %q, %v; want 203.0.113.20", got, err)
	}
}

func TestPublicDBServiceAddressIsEmptyUntilAssigned(t *testing.T) {
	c := newFakeClient(&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: dbEndpointSvcName, Namespace: dbEndpointNS}})
	got, err := c.PublicDBServiceAddress(context.Background(), dbEndpointNS, dbEndpointSvcName)
	if err != nil || got != "" {
		t.Fatalf("address = %q, %v; want empty", got, err)
	}
}

func TestPublicDBServiceAddressRefusesAMissingService(t *testing.T) {
	c := newFakeClient()
	if _, err := c.PublicDBServiceAddress(context.Background(), dbEndpointNS, dbEndpointSvcName); err == nil {
		t.Fatal("a missing Service must be an error, not an empty address")
	}
}

func TestMockPublicDBServiceAddressFollowsThePoolTheSpecNames(t *testing.T) {
	mock := NewMockClient()
	mock.PoolAddresses = map[string]string{"": "203.0.113.10", "excalibase-db-quarantine": "203.0.113.20"}
	ctx := context.Background()
	spec := dbEndpointSpec()
	if err := mock.EnsurePublicDBService(ctx, dbEndpointNS, spec); err != nil {
		t.Fatal(err)
	}
	if got, _ := mock.PublicDBServiceAddress(ctx, dbEndpointNS, spec.Name); got != "203.0.113.10" {
		t.Fatalf("default pool address = %q", got)
	}
	spec.AddressPool = "excalibase-db-quarantine"
	_ = mock.EnsurePublicDBService(ctx, dbEndpointNS, spec)
	if got, _ := mock.PublicDBServiceAddress(ctx, dbEndpointNS, spec.Name); got != "203.0.113.20" {
		t.Fatalf("quarantine pool address = %q", got)
	}
}

func TestMockServiceKeepsItsAddressWhenTheSpecNamesNoPool(t *testing.T) {
	mock := NewMockClient()
	mock.PoolAddresses = map[string]string{"": "203.0.113.10", "excalibase-db-quarantine": "203.0.113.20"}
	ctx := context.Background()
	spec := dbEndpointSpec()
	spec.AddressPool = "excalibase-db-quarantine"
	if err := mock.EnsurePublicDBService(ctx, dbEndpointNS, spec); err != nil {
		t.Fatal(err)
	}
	spec.AddressPool = ""
	if err := mock.EnsurePublicDBService(ctx, dbEndpointNS, spec); err != nil {
		t.Fatal(err)
	}
	if got, _ := mock.PublicDBServiceAddress(ctx, dbEndpointNS, spec.Name); got != "203.0.113.20" {
		t.Fatalf("a spec with no pool moved the Service to %q; MetalLB keeps the current address", got)
	}
}
