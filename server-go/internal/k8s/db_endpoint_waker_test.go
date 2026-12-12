package k8s

import (
	"context"
	"maps"
	"testing"

	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/excalibase/provisioning-poc/internal/domain"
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
// same Service (address, port, source ranges), a selector no pod carries, and an endpoint of
// ours at the waker's address on the same port number.
func TestRouteToWaker_PointsThePublicPortAtTheWaker(t *testing.T) {
	c := routedToWaker(t)
	svc, err := c.clientset.CoreV1().Services(dbEndpointNS).Get(context.Background(), dbEndpointSvcName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(svc.Spec.Selector, wakerHoldSelector) || svc.Annotations[WakerRoutedAnnotation] != "node-1" {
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
	if !maps.Equal(svc.Spec.Selector, wakerHoldSelector) || svc.Annotations[WakerRoutedAnnotation] != "node-1" {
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

// The EndpointSlice controller writes a slice of the database pod for every
// Service with a selector. A Service with none leaves slices it already wrote
// untouched, and one it recreates in the instant between the selector going and
// its slice being dropped is never emptied (review of PR 1012). So the sleeping
// Service keeps a selector no pod carries: the controller then empties its own
// slices itself, whenever they appear.
func TestRouteToWaker_TheServiceKeepsASelectorNoPodCarries(t *testing.T) {
	c := routedToWaker(t)
	svc, err := c.clientset.CoreV1().Services(dbEndpointNS).Get(context.Background(), dbEndpointSvcName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(svc.Spec.Selector) == 0 {
		t.Fatal("a Service with no selector leaves the controller's slices as they are")
	}
	pod := labels.Set(PostgresInstanceSelector(domain.NewInfraNames("proj-abc")))
	if labels.SelectorFromSet(svc.Spec.Selector).Matches(pod) {
		t.Fatalf("the selector %v still matches the database pod %v", svc.Spec.Selector, pod)
	}
}
