package k8s

import (
	"context"
	"slices"
	"testing"

	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const wakerAddress = "10.42.0.17"

func routedToWaker(t *testing.T) *Client {
	t.Helper()
	c := newFakeClient(cnpgReadWriteService())
	ctx := context.Background()
	if err := c.EnsurePublicDBService(ctx, dbEndpointNS, dbEndpointSpec()); err != nil {
		t.Fatal(err)
	}
	if err := c.RoutePublicDBServiceToWaker(ctx, dbEndpointNS, dbEndpointSvcName, "node-1", wakerAddress); err != nil {
		t.Fatalf("route to the waker: %v", err)
	}
	return c
}

func storedWakerSlice(t *testing.T, c *Client) (*discoveryv1.EndpointSlice, error) {
	t.Helper()
	return c.clientset.DiscoveryV1().EndpointSlices(dbEndpointNS).Get(context.Background(), WakerSliceName(dbEndpointSvcName), metav1.GetOptions{})
}

// EXC-995: while the database sleeps, its public port reaches the waker: the
// same Service (address, port, source ranges), no selector, and an endpoint of
// ours at the waker's address on the same port number.
func TestRouteToWaker_PointsThePublicPortAtTheWaker(t *testing.T) {
	c := routedToWaker(t)
	svc, err := c.clientset.CoreV1().Services(dbEndpointNS).Get(context.Background(), dbEndpointSvcName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(svc.Spec.Selector) != 0 || svc.Annotations[WakerRoutedAnnotation] != "node-1" {
		t.Fatalf("selector %v, annotations %v", svc.Spec.Selector, svc.Annotations)
	}
	if svc.Spec.Ports[0].Port != 30111 || svc.Annotations[metalLBSharedIPAnnotation] != "excalibase-db-edge" {
		t.Fatalf("the public port changed: %+v %v", svc.Spec.Ports, svc.Annotations)
	}
	slice, err := storedWakerSlice(t, c)
	if err != nil {
		t.Fatal(err)
	}
	if slice.Labels[discoveryv1.LabelServiceName] != dbEndpointSvcName || slice.Labels[discoveryv1.LabelManagedBy] != wakerSliceManagedBy {
		t.Fatalf("labels %v", slice.Labels)
	}
	if len(slice.Endpoints) != 1 || slice.Endpoints[0].Addresses[0] != wakerAddress || slice.AddressType != discoveryv1.AddressTypeIPv4 {
		t.Fatalf("endpoints %+v", slice.Endpoints)
	}
	if len(slice.Ports) != 1 || *slice.Ports[0].Port != 30111 || *slice.Ports[0].Name != svc.Spec.Ports[0].Name {
		t.Fatalf("ports %+v", slice.Ports)
	}
}

// A re-render of the Service while the database sleeps (an allow-list change)
// keeps it on the waker.
func TestEnsurePublicDBService_KeepsAWakerRoute(t *testing.T) {
	c := routedToWaker(t)
	spec := dbEndpointSpec()
	spec.SourceRanges = []string{"203.0.113.0/24"}
	if err := c.EnsurePublicDBService(context.Background(), dbEndpointNS, spec); err != nil {
		t.Fatal(err)
	}
	svc, _ := c.clientset.CoreV1().Services(dbEndpointNS).Get(context.Background(), dbEndpointSvcName, metav1.GetOptions{})
	if len(svc.Spec.Selector) != 0 || svc.Annotations[WakerRoutedAnnotation] != "node-1" {
		t.Fatalf("the re-render took the route away: selector %v, annotations %v", svc.Spec.Selector, svc.Annotations)
	}
	if len(svc.Spec.LoadBalancerSourceRanges) != 1 {
		t.Fatalf("the re-render did not land: %v", svc.Spec.LoadBalancerSourceRanges)
	}
}

func TestRouteToDatabase_PutsTheSelectorBackAndDropsTheWakersEndpoint(t *testing.T) {
	c := routedToWaker(t)
	if err := c.RoutePublicDBServiceToDatabase(context.Background(), dbEndpointNS, dbEndpointSvcName, dbEndpointRWName); err != nil {
		t.Fatal(err)
	}
	svc, _ := c.clientset.CoreV1().Services(dbEndpointNS).Get(context.Background(), dbEndpointSvcName, metav1.GetOptions{})
	if svc.Spec.Selector["cnpg.io/cluster"] != "proj-abc-postgres" {
		t.Fatalf("selector %v", svc.Spec.Selector)
	}
	if _, routed := svc.Annotations[WakerRoutedAnnotation]; routed {
		t.Fatal("still marked as routed to the waker")
	}
	if _, err := storedWakerSlice(t, c); !apierrors.IsNotFound(err) {
		t.Fatalf("the waker's endpoint stayed: %v", err)
	}
	// Twice is the same as once.
	if err := c.RoutePublicDBServiceToDatabase(context.Background(), dbEndpointNS, dbEndpointSvcName, dbEndpointRWName); err != nil {
		t.Fatal(err)
	}
}

// Without a public Service there is nothing to route, and no endpoint is made.
func TestRouteToWaker_RefusesWithoutThePublicService(t *testing.T) {
	c := newFakeClient(cnpgReadWriteService())
	if err := c.RoutePublicDBServiceToWaker(context.Background(), dbEndpointNS, dbEndpointSvcName, "node-1", wakerAddress); err == nil {
		t.Fatal("routed a Service that does not exist")
	}
	if _, err := storedWakerSlice(t, c); !apierrors.IsNotFound(err) {
		t.Fatalf("an endpoint was made: %v", err)
	}
}

func TestRouteToWaker_RefusesAnAddressThatIsNotAnIP(t *testing.T) {
	c := newFakeClient(cnpgReadWriteService())
	_ = c.EnsurePublicDBService(context.Background(), dbEndpointNS, dbEndpointSpec())
	if err := c.RoutePublicDBServiceToWaker(context.Background(), dbEndpointNS, dbEndpointSvcName, "node-1", "waker.example"); err == nil {
		t.Fatal("routed to a name")
	}
}

func TestPublicDBServiceRoute_ReadsThePortAndTheWaker(t *testing.T) {
	c := newFakeClient(cnpgReadWriteService())
	ctx := context.Background()
	if route, err := c.PublicDBServiceRoute(ctx, dbEndpointNS, dbEndpointSvcName); err != nil || route.Exists {
		t.Fatalf("no Service: %+v, %v", route, err)
	}
	_ = c.EnsurePublicDBService(ctx, dbEndpointNS, dbEndpointSpec())
	if route, err := c.PublicDBServiceRoute(ctx, dbEndpointNS, dbEndpointSvcName); err != nil || !route.Exists || route.Port != 30111 || route.WakerNode != "" {
		t.Fatalf("to the database: %+v, %v", route, err)
	}
	_ = c.RoutePublicDBServiceToWaker(ctx, dbEndpointNS, dbEndpointSvcName, "node-1", wakerAddress)
	if route, err := c.PublicDBServiceRoute(ctx, dbEndpointNS, dbEndpointSvcName); err != nil || route.Port != 30111 || route.WakerNode != "node-1" {
		t.Fatalf("to the waker: %+v, %v", route, err)
	}
}

// A Service already gone (its project deleted) leaves only the waker's endpoint to drop.
func TestRouteToDatabase_AServiceAlreadyGoneIsNotAnError(t *testing.T) {
	c := routedToWaker(t)
	_ = c.clientset.CoreV1().Services(dbEndpointNS).Delete(context.Background(), dbEndpointSvcName, metav1.DeleteOptions{})
	if err := c.RoutePublicDBServiceToDatabase(context.Background(), dbEndpointNS, dbEndpointSvcName, dbEndpointRWName); err != nil {
		t.Fatal(err)
	}
	if _, err := storedWakerSlice(t, c); !apierrors.IsNotFound(err) {
		t.Fatalf("the waker's endpoint stayed: %v", err)
	}
}

func controllerSlice(name, service string) *discoveryv1.EndpointSlice {
	return &discoveryv1.EndpointSlice{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: dbEndpointNS, Labels: map[string]string{
			discoveryv1.LabelServiceName: service, discoveryv1.LabelManagedBy: endpointSliceControllerName,
		}},
		AddressType: discoveryv1.AddressTypeIPv4,
		Endpoints:   []discoveryv1.Endpoint{{Addresses: []string{"10.42.0.8"}}},
	}
}

// The EndpointSlice controller leaves a selectorless Service alone, slices
// included: the database pod's endpoint would stay beside the waker's and
// take a share of the clients while the database sleeps (seen on k3s 1.35).
func TestRouteToWaker_DropsTheControllersEndpointsOfTheDatabase(t *testing.T) {
	c := newFakeClient(cnpgReadWriteService())
	ctx := context.Background()
	if err := c.EnsurePublicDBService(ctx, dbEndpointNS, dbEndpointSpec()); err != nil {
		t.Fatal(err)
	}
	store := c.clientset.DiscoveryV1().EndpointSlices(dbEndpointNS)
	for _, slice := range []*discoveryv1.EndpointSlice{
		controllerSlice(dbEndpointSvcName+"-abcde", dbEndpointSvcName),
		controllerSlice(dbEndpointSvcName+"-fghij", dbEndpointSvcName),
		controllerSlice("other-xyz", "other"),
	} {
		if _, err := store.Create(ctx, slice, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.RoutePublicDBServiceToWaker(ctx, dbEndpointNS, dbEndpointSvcName, "node-1", wakerAddress); err != nil {
		t.Fatal(err)
	}
	left, err := store.List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, slice := range left.Items {
		names = append(names, slice.Name)
	}
	if len(names) != 2 || !slices.Contains(names, WakerSliceName(dbEndpointSvcName)) || !slices.Contains(names, "other-xyz") {
		t.Fatalf("slices left %v, want the waker's and the other Service's", names)
	}
}
