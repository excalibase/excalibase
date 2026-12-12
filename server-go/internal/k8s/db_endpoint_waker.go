package k8s

import (
	"context"
	"fmt"
	"maps"
	"net/netip"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
)

// While a serverless database sleeps, its public Service keeps its address,
// port and source ranges but has no selector, and an EndpointSlice of ours
// sends the port to the waker on the server holding the disk, on the same port
// number (EXC-995). Waking puts the CNPG selector back and drops the slice.

const (
	// WakerRoutedAnnotation marks a public Service routed to the waker; its
	// value is the server whose waker answers.
	WakerRoutedAnnotation = "excalibase.io/waker-node"
	wakerSliceManagedBy   = "waker.excalibase.io"
	// endpointSliceControllerName manages the slices of a Service with a selector.
	endpointSliceControllerName = "endpointslice-controller.k8s.io"
)

const (
	errRouteToWaker = "route %s to the waker: %w"
	errReadService  = "read %s: %w"
)

// WakerSliceName is the EndpointSlice that routes a Service to the waker.
func WakerSliceName(service string) string { return service + "-waker" }

// RoutePublicDBServiceToWaker sends the Service's port to the waker at address.
// The slice is written first, so the port is never left without an endpoint.
func (c *Client) RoutePublicDBServiceToWaker(ctx context.Context, namespace, service, node, address string) error {
	ip, err := netip.ParseAddr(address)
	if err != nil {
		return fmt.Errorf("route %s to the waker: %q is not an address", service, address)
	}
	services := c.clientset.CoreV1().Services(namespace)
	svc, err := services.Get(ctx, service, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf(errRouteToWaker, service, err)
	}
	if len(svc.Spec.Ports) == 0 {
		return fmt.Errorf("route %s to the waker: the Service has no port", service)
	}
	if err := c.putWakerSlice(ctx, namespace, svc, ip); err != nil {
		return err
	}
	routed := svc.DeepCopy()
	routed.Spec.Selector = nil
	routed.Annotations = maps.Clone(svc.Annotations)
	if routed.Annotations == nil {
		routed.Annotations = map[string]string{}
	}
	routed.Annotations[WakerRoutedAnnotation] = node
	if _, err := services.Update(ctx, routed, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf(errRouteToWaker, service, err)
	}
	return c.dropControllerSlices(ctx, namespace, service)
}

// dropControllerSlices deletes the database pod's endpoints, which the
// EndpointSlice controller leaves behind once the Service has no selector.
// Putting the selector back makes the controller write them again.
func (c *Client) dropControllerSlices(ctx context.Context, namespace, service string) error {
	slices := c.clientset.DiscoveryV1().EndpointSlices(namespace)
	owned := labels.Set{discoveryv1.LabelServiceName: service, discoveryv1.LabelManagedBy: endpointSliceControllerName}
	list, err := slices.List(ctx, metav1.ListOptions{LabelSelector: owned.String()})
	if err != nil {
		return fmt.Errorf(errRouteToWaker, service, err)
	}
	for _, slice := range list.Items {
		if err := slices.Delete(ctx, slice.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf(errRouteToWaker, service, err)
		}
	}
	return nil
}

// RoutePublicDBServiceToDatabase puts the CNPG selector back, then drops the
// waker's slice. A Service already routed to the database is left as it is,
// and one already gone leaves only the slice to drop.
func (c *Client) RoutePublicDBServiceToDatabase(ctx context.Context, namespace, service, readWriteService string) error {
	services := c.clientset.CoreV1().Services(namespace)
	svc, err := services.Get(ctx, service, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("route %s to the database: %w", service, err)
	}
	if _, routed := svc.Annotations[WakerRoutedAnnotation]; routed {
		selector, err := c.readWriteSelector(ctx, namespace, readWriteService)
		if err != nil {
			return err
		}
		back := svc.DeepCopy()
		back.Spec.Selector = selector
		back.Annotations = maps.Clone(svc.Annotations)
		delete(back.Annotations, WakerRoutedAnnotation)
		if _, err := services.Update(ctx, back, metav1.UpdateOptions{}); err != nil {
			return fmt.Errorf("route %s to the database: %w", service, err)
		}
	}
	err = c.clientset.DiscoveryV1().EndpointSlices(namespace).Delete(ctx, WakerSliceName(service), metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("drop the waker's endpoint of %s: %w", service, err)
	}
	return nil
}

func (c *Client) putWakerSlice(ctx context.Context, namespace string, svc *corev1.Service, ip netip.Addr) error {
	slices := c.clientset.DiscoveryV1().EndpointSlices(namespace)
	desired := wakerSlice(namespace, svc, ip)
	existing, err := slices.Get(ctx, desired.Name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		_, err = slices.Create(ctx, desired, metav1.CreateOptions{})
	case err == nil:
		desired.ResourceVersion = existing.ResourceVersion
		_, err = slices.Update(ctx, desired, metav1.UpdateOptions{})
	}
	if err != nil {
		return fmt.Errorf(errRouteToWaker, svc.Name, err)
	}
	return nil
}

func wakerSlice(namespace string, svc *corev1.Service, ip netip.Addr) *discoveryv1.EndpointSlice {
	addressType := discoveryv1.AddressTypeIPv4
	if ip.Is6() {
		addressType = discoveryv1.AddressTypeIPv6
	}
	ready := true
	name := svc.Spec.Ports[0].Name
	port := svc.Spec.Ports[0].Port
	protocol := corev1.ProtocolTCP
	return &discoveryv1.EndpointSlice{
		ObjectMeta: metav1.ObjectMeta{
			Name: WakerSliceName(svc.Name), Namespace: namespace,
			Labels: map[string]string{discoveryv1.LabelServiceName: svc.Name, discoveryv1.LabelManagedBy: wakerSliceManagedBy},
		},
		AddressType: addressType,
		Endpoints:   []discoveryv1.Endpoint{{Addresses: []string{ip.String()}, Conditions: discoveryv1.EndpointConditions{Ready: &ready}}},
		Ports:       []discoveryv1.EndpointPort{{Name: &name, Port: &port, Protocol: &protocol}},
	}
}

// keepWakerRoute keeps a re-rendered Service on the waker while its database sleeps.
func keepWakerRoute(existing, updated *corev1.Service) {
	node, routed := existing.Annotations[WakerRoutedAnnotation]
	if !routed {
		return
	}
	updated.Spec.Selector = nil
	if updated.Annotations == nil {
		updated.Annotations = map[string]string{}
	}
	updated.Annotations[WakerRoutedAnnotation] = node
}

// PublicDBRoute is where a public Service points.
type PublicDBRoute struct {
	Exists bool
	Port   int
	// WakerNode is the server whose waker answers, empty when the database does.
	WakerNode string
}

// PublicDBServiceRoute reads the Service's port and whether the waker answers it.
func (c *Client) PublicDBServiceRoute(ctx context.Context, namespace, service string) (PublicDBRoute, error) {
	svc, err := c.clientset.CoreV1().Services(namespace).Get(ctx, service, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return PublicDBRoute{}, nil
	}
	if err != nil {
		return PublicDBRoute{}, fmt.Errorf(errReadService, service, err)
	}
	if len(svc.Spec.Ports) == 0 {
		return PublicDBRoute{}, fmt.Errorf("read %s: the Service has no port", service)
	}
	return PublicDBRoute{Exists: true, Port: int(svc.Spec.Ports[0].Port), WakerNode: svc.Annotations[WakerRoutedAnnotation]}, nil
}
