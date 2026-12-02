package k8s

import (
	"context"
	"reflect"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	ipv6SvcName = "proj-abc-postgres-public-v6"
	ipv6Address = "2001:db8:0:2a:db00::10"
	ipv6Pool    = "excalibase-db-edge-v6"
)

func ipv6Spec() PublicDBServiceSpec {
	spec := dbEndpointSpec()
	spec.Name = ipv6SvcName
	spec.IPv6Address = ipv6Address
	spec.AddressPool = ipv6Pool
	spec.SharedIPKey = "proj-abc-v6"
	spec.StandardPort = 5432
	spec.SourceRanges = []string{"100::/64"}
	return spec
}

func getService(t *testing.T, c *Client, name string) *corev1.Service {
	t.Helper()
	svc, err := c.clientset.CoreV1().Services(dbEndpointNS).Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("service %s: %v", name, err)
	}
	return svc
}

// MetalLB refuses a dual-stack Service whose loadBalancerIPs name one family,
// so the database's own IPv6 address is a single-stack Service of its own.
func TestEnsurePublicDBServiceRendersTheIPv6AddressSingleStack(t *testing.T) {
	c := newFakeClient(cnpgReadWriteService())
	if err := c.EnsurePublicDBService(context.Background(), dbEndpointNS, ipv6Spec()); err != nil {
		t.Fatalf("EnsurePublicDBService: %v", err)
	}
	svc := getService(t, c, ipv6SvcName)
	if svc.Spec.IPFamilyPolicy == nil || *svc.Spec.IPFamilyPolicy != corev1.IPFamilyPolicySingleStack {
		t.Fatalf("ipFamilyPolicy = %v", svc.Spec.IPFamilyPolicy)
	}
	if !reflect.DeepEqual(svc.Spec.IPFamilies, []corev1.IPFamily{corev1.IPv6Protocol}) {
		t.Fatalf("ipFamilies = %v", svc.Spec.IPFamilies)
	}
	want := map[string]string{
		metalLBSharedIPAnnotation:    "proj-abc-v6",
		metalLBAddressPoolAnnotation: ipv6Pool,
		metalLBLoadBalancerIPs:       ipv6Address,
	}
	if !reflect.DeepEqual(svc.Annotations, want) {
		t.Fatalf("annotations = %v", svc.Annotations)
	}
	var ports []int32
	for _, port := range svc.Spec.Ports {
		ports = append(ports, port.Port)
	}
	if !reflect.DeepEqual(ports, []int32{30111, 5432}) || svc.Spec.Ports[1].Name != "postgres-std" {
		t.Fatalf("ports = %v (%v); want the project's port and the standard one", ports, svc.Spec.Ports)
	}
	if !reflect.DeepEqual(svc.Spec.LoadBalancerSourceRanges, []string{"100::/64"}) {
		t.Fatalf("source ranges = %v", svc.Spec.LoadBalancerSourceRanges)
	}
}

func TestEnsurePublicDBServiceIPv6StandardPortIsNotRepeated(t *testing.T) {
	c := newFakeClient(cnpgReadWriteService())
	spec := ipv6Spec()
	spec.Port = 5432
	if err := c.EnsurePublicDBService(context.Background(), dbEndpointNS, spec); err != nil {
		t.Fatal(err)
	}
	if got := getService(t, c, ipv6SvcName).Spec.Ports; len(got) != 1 {
		t.Fatalf("ports = %v, want one", got)
	}
}

func TestEnsurePublicDBServiceIPv6UpdateKeepsTheFamilyAndNewRanges(t *testing.T) {
	c := newFakeClient(cnpgReadWriteService())
	ctx := context.Background()
	if err := c.EnsurePublicDBService(ctx, dbEndpointNS, ipv6Spec()); err != nil {
		t.Fatal(err)
	}
	opened := ipv6Spec()
	opened.SourceRanges = []string{"2001:db8:1::/48"}
	if err := c.EnsurePublicDBService(ctx, dbEndpointNS, opened); err != nil {
		t.Fatal(err)
	}
	svc := getService(t, c, ipv6SvcName)
	if !reflect.DeepEqual(svc.Spec.LoadBalancerSourceRanges, []string{"2001:db8:1::/48"}) || *svc.Spec.IPFamilyPolicy != corev1.IPFamilyPolicySingleStack {
		t.Fatalf("updated = %v %v", svc.Spec.LoadBalancerSourceRanges, svc.Spec.IPFamilyPolicy)
	}
}

// With no IPv6 address the Service is exactly what it was before EXC-925.
func TestEnsurePublicDBServiceWithoutIPv6RendersNoFamilyOrExtraPort(t *testing.T) {
	c := newFakeClient(cnpgReadWriteService())
	spec := dbEndpointSpec()
	spec.StandardPort = 5432 // ignored without an IPv6 address
	if err := c.EnsurePublicDBService(context.Background(), dbEndpointNS, spec); err != nil {
		t.Fatal(err)
	}
	before := buildPublicDBService(dbEndpointNS, dbEndpointSpec(), cnpgReadWriteService().Spec.Selector)
	svc := getService(t, c, dbEndpointSvcName)
	if !reflect.DeepEqual(svc.Spec, before.Spec) || !reflect.DeepEqual(svc.Annotations, before.Annotations) {
		t.Fatalf("spec = %+v\nwant %+v", svc.Spec, before.Spec)
	}
	if svc.Spec.IPFamilyPolicy != nil || svc.Spec.IPFamilies != nil {
		t.Fatalf("family set without IPv6: %v %v", svc.Spec.IPFamilyPolicy, svc.Spec.IPFamilies)
	}
}

func TestPublicDBServiceAddressReadsTheIPv6Ingress(t *testing.T) {
	assigned := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: ipv6SvcName, Namespace: dbEndpointNS},
		Status: corev1.ServiceStatus{LoadBalancer: corev1.LoadBalancerStatus{
			Ingress: []corev1.LoadBalancerIngress{{IP: ipv6Address}},
		}},
	}
	got, err := newFakeClient(assigned).PublicDBServiceAddress(context.Background(), dbEndpointNS, ipv6SvcName)
	if err != nil || got != ipv6Address {
		t.Fatalf("address = %q, %v", got, err)
	}
}

func TestMockPublicDBServiceAddressAnswersTheIPv6AddressOnceAssigned(t *testing.T) {
	mock := NewMockClient()
	ctx := context.Background()
	if err := mock.EnsurePublicDBService(ctx, dbEndpointNS, ipv6Spec()); err != nil {
		t.Fatal(err)
	}
	if got, _ := mock.PublicDBServiceAddress(ctx, dbEndpointNS, ipv6SvcName); got != ipv6Address {
		t.Fatalf("mock address = %q", got)
	}
	mock.IPv6Unassigned = map[string]bool{ipv6SvcName: true}
	if got, _ := mock.PublicDBServiceAddress(ctx, dbEndpointNS, ipv6SvcName); got != "" {
		t.Fatalf("an unassigned IPv6 Service answers no address, got %q", got)
	}
}
