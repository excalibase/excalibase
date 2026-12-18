package k8s

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// A project's public database endpoint is one Kubernetes Service of type
// LoadBalancer (EXC-410). Several such Services carry MetalLB's shared-IP
// annotation with a common key, so they all land on one public address and
// take a port each; Kubernetes then does the routing and there is no edge
// process of ours to configure, reload or keep alive.
//
// TLS is not terminated here. The session is encrypted all the way to
// Postgres, so nothing at the edge ever holds a tenant's credentials — which
// is also why this Service needs no secret of any kind.

const (
	// metalLBSharedIPAnnotation is what puts several LoadBalancer Services
	// on one address. MetalLB grants the same IP to every Service whose
	// value matches (and whose ports do not collide, which the port
	// allocator guarantees).
	metalLBSharedIPAnnotation = "metallb.universe.tf/allow-shared-ip"

	// metalLBAddressPoolAnnotation pins a Service to one named pool, which is
	// how an isolated database moves to its own address (EXC-921).
	metalLBAddressPoolAnnotation = "metallb.universe.tf/address-pool"
	// ciliumSourceRangesPolicyAnnotation turns loadBalancerSourceRanges from an
	// allow list into a deny list on a Cilium datapath (1.17+). kube-proxy
	// ignores it and would admit only the listed addresses, so a deny list is
	// only ever rendered where the operator has said the datapath is Cilium.
	ciliumSourceRangesPolicyAnnotation = "service.cilium.io/src-ranges-policy"
	ciliumSourceRangesDeny             = "deny"

	// metalLBLoadBalancerIPs names the one address a database's IPv6 Service
	// takes from its pool (EXC-925); the pool never auto-assigns.
	metalLBLoadBalancerIPs = "metallb.universe.tf/loadBalancerIPs"

	// postgresPort is the port inside the pod. Only the published port
	// varies per project; the database always listens on 5432.
	postgresPort = 5432

	// dbEndpointManagedByLabel marks the Services this platform owns, so an
	// operator can tell ours from the ones the CNPG operator creates.
	dbEndpointManagedByLabel = "app.kubernetes.io/managed-by"
	dbEndpointProjectLabel   = "excalibase.io/project"
	dbEndpointManagedByValue = "excalibase-provisioning"
)

// PublicDBServiceSpec describes one project's public database endpoint.
//
// ReadWriteService names the CNPG-owned Service for the project's cluster.
// Its selector is copied rather than reconstructed: the operator decides
// which labels mark the primary and has changed them between releases, so
// reading the selector it actually wrote is the only way to be sure the
// public port reaches the primary and not a replica or nothing at all.
type PublicDBServiceSpec struct {
	Name             string // the Service to create, domain.DBEndpointServiceName
	Port             int    // the public TCP port this project holds
	ReadWriteService string // the CNPG read-write Service to copy the selector from
	SharedIPKey      string // MetalLB sharing key, common to every project in a pool
	// AddressPool is the MetalLB pool the Service must take its address from;
	// empty leaves the choice to MetalLB, as every Service had before EXC-921.
	AddressPool string
	ProjectID   string
	// TargetPort is the port inside the pod. Zero means Postgres, which is
	// every project. A DocumentDB project has a second Service pointed at the
	// gateway's port instead (EXC-409) — the same pod and therefore the same
	// selector, because the gateway is a container beside Postgres rather
	// than a workload of its own.
	TargetPort int
	// PortName names the port on the Service. Empty means "postgres".
	PortName string
	// SourceRanges are the client addresses the datapath admits (EXC-665);
	// nil admits any address.
	SourceRanges []string
	// DenySourceRanges reads SourceRanges as the addresses to refuse instead of
	// the only ones to admit (EXC-923); every other address is admitted.
	DenySourceRanges bool
	// NoNodePorts keeps the Service off every node's NodePort, which would
	// answer outside SourceRanges.
	NoNodePorts bool
	// NodePort, when set, also publishes the Service on every node at this number.
	NodePort int
	// IPv6Address renders the Service single-stack IPv6 on this address of
	// AddressPool (EXC-925). Empty renders it as before.
	IPv6Address string
	// StandardPort is the protocol's usual port, answered beside Port on the
	// database's own IPv6 address; ignored without one.
	StandardPort int
}

// EnsurePublicDBService creates the project's public LoadBalancer Service, or
// re-renders an existing one onto the port the project currently holds.
// Idempotent, so a retried enable and a resume after a pause both converge.
func (c *Client) EnsurePublicDBService(ctx context.Context, namespace string, spec PublicDBServiceSpec) error {
	err := c.ensurePublicDBService(ctx, namespace, spec)
	if spec.NodePort != 0 && nodePortTaken(err) {
		// Another Service holds the number: the database stays reachable on the shared address alone.
		log.Printf("WARN: node port %d is taken; %s/%s answers on its load balancer address only", spec.NodePort, namespace, spec.Name)
		spec.NodePort = 0
		return c.ensurePublicDBService(ctx, namespace, spec)
	}
	return err
}

// nodePortTaken is the API server's refusal of a node port another Service holds.
func nodePortTaken(err error) bool {
	return apierrors.IsInvalid(err) && strings.Contains(err.Error(), "already allocated")
}

func (c *Client) ensurePublicDBService(ctx context.Context, namespace string, spec PublicDBServiceSpec) error {
	if spec.DenySourceRanges && len(spec.SourceRanges) == 0 {
		return fmt.Errorf("render public database service %s: a deny list names at least one address", spec.Name)
	}
	selector, err := c.readWriteSelector(ctx, namespace, spec.ReadWriteService)
	if err != nil {
		return err
	}
	services := c.clientset.CoreV1().Services(namespace)
	desired := buildPublicDBService(namespace, spec, selector)

	existing, err := services.Get(ctx, spec.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		if _, err := services.Create(ctx, desired, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("create public database service: %w", err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("read public database service: %w", err)
	}

	updated := existing.DeepCopy()
	updated.Labels = desired.Labels
	updated.Annotations = desired.Annotations
	updated.Spec.Type = desired.Spec.Type
	updated.Spec.Selector = desired.Spec.Selector
	updated.Spec.Ports = desired.Spec.Ports
	updated.Spec.LoadBalancerSourceRanges = desired.Spec.LoadBalancerSourceRanges
	updated.Spec.AllocateLoadBalancerNodePorts = desired.Spec.AllocateLoadBalancerNodePorts
	if desired.Spec.IPFamilyPolicy != nil {
		updated.Spec.IPFamilyPolicy, updated.Spec.IPFamilies = desired.Spec.IPFamilyPolicy, desired.Spec.IPFamilies
	}
	keepWakerRoute(existing, updated)
	if _, err := services.Update(ctx, updated, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("update public database service: %w", err)
	}
	return nil
}

// PublicDBServiceExists reports whether the project's Service is present. A
// project with no Service refuses connections, which is the honest answer for
// one that is paused, being deleted or restoring.
func (c *Client) PublicDBServiceExists(ctx context.Context, namespace, name string) (bool, error) {
	_, err := c.clientset.CoreV1().Services(namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check public database service: %w", err)
	}
	return true, nil
}

// PublicDBServiceSourceRanges reads back the addresses the Service admits, so
// a changed allow-list is recorded only once the Service carries it.
func (c *Client) PublicDBServiceSourceRanges(ctx context.Context, namespace, name string) ([]string, error) {
	svc, err := c.clientset.CoreV1().Services(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("read public database service: %w", err)
	}
	return svc.Spec.LoadBalancerSourceRanges, nil
}

// PublicDBServiceAddress reads back the address MetalLB assigned, empty while
// none is. A missing Service is an error, never an empty answer.
func (c *Client) PublicDBServiceAddress(ctx context.Context, namespace, name string) (string, error) {
	svc, err := c.clientset.CoreV1().Services(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("read public database service: %w", err)
	}
	for _, ingress := range svc.Status.LoadBalancer.Ingress {
		if ingress.IP != "" {
			return ingress.IP, nil
		}
	}
	return "", nil
}

// PublicDBServiceSourceDeny reads back whether the Service carries its ranges
// as a deny list (EXC-923), so a ban is recorded only once the datapath will
// read it that way.
func (c *Client) PublicDBServiceSourceDeny(ctx context.Context, namespace, name string) (bool, error) {
	svc, err := c.clientset.CoreV1().Services(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return false, fmt.Errorf("read public database service: %w", err)
	}
	return svc.Annotations[ciliumSourceRangesPolicyAnnotation] == ciliumSourceRangesDeny, nil
}

// DeletePublicDBService removes the project's Service so the port stops
// answering. Deleting one that is already gone succeeds: a teardown or a
// pause may be retried.
func (c *Client) DeletePublicDBService(ctx context.Context, namespace, name string) error {
	err := c.clientset.CoreV1().Services(namespace).Delete(ctx, name, metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete public database service: %w", err)
	}
	return nil
}

// readWriteSelector returns the selector the CNPG operator put on the
// cluster's read-write Service. A missing Service is refused rather than
// guessed around: a LoadBalancer with an invented selector would publish a
// port that reaches nothing, or worse, the wrong pod.
func (c *Client) readWriteSelector(ctx context.Context, namespace, name string) (map[string]string, error) {
	svc, err := c.clientset.CoreV1().Services(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("read cluster read-write service %s/%s: %w", namespace, name, err)
	}
	if len(svc.Spec.Selector) == 0 {
		return nil, fmt.Errorf("cluster read-write service %s/%s has no selector to copy", namespace, name)
	}
	selector := make(map[string]string, len(svc.Spec.Selector))
	for key, value := range svc.Spec.Selector {
		selector[key] = value
	}
	return selector, nil
}

// serviceTargetPort is the port inside the pod this Service forwards to.
func serviceTargetPort(spec PublicDBServiceSpec) int {
	if spec.TargetPort > 0 {
		return spec.TargetPort
	}
	return postgresPort
}

// servicePortName names the port, so an operator reading the Service can see
// which protocol it carries.
func servicePortName(spec PublicDBServiceSpec) string {
	if spec.PortName != "" {
		return spec.PortName
	}
	return "postgres"
}

func buildPublicDBService(namespace string, spec PublicDBServiceSpec, selector map[string]string) *corev1.Service {
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      spec.Name,
			Namespace: namespace,
			Labels: map[string]string{
				dbEndpointManagedByLabel: dbEndpointManagedByValue,
				dbEndpointProjectLabel:   spec.ProjectID,
			},
			Annotations: map[string]string{
				metalLBSharedIPAnnotation: spec.SharedIPKey,
			},
		},
		Spec: corev1.ServiceSpec{
			Type:     corev1.ServiceTypeLoadBalancer,
			Selector: selector,
			Ports: []corev1.ServicePort{{
				Name:       servicePortName(spec),
				Port:       int32(spec.Port),
				TargetPort: intstr.FromInt(serviceTargetPort(spec)),
				Protocol:   corev1.ProtocolTCP,
				NodePort:   int32(spec.NodePort),
			}},
		},
	}
	if spec.AddressPool != "" {
		svc.Annotations[metalLBAddressPoolAnnotation] = spec.AddressPool
	}
	if spec.DenySourceRanges {
		svc.Annotations[ciliumSourceRangesPolicyAnnotation] = ciliumSourceRangesDeny
	}
	if len(spec.SourceRanges) > 0 {
		svc.Spec.LoadBalancerSourceRanges = slices.Clone(spec.SourceRanges)
	}
	if spec.NoNodePorts {
		allocate := false
		svc.Spec.AllocateLoadBalancerNodePorts = &allocate
	}
	if spec.IPv6Address != "" {
		renderIPv6(svc, spec)
	}
	return svc
}

// renderIPv6 pins the Service to the database's own IPv6 address. It is a
// Service of its own: MetalLB refuses a dual-stack Service whose
// loadBalancerIPs name only one family, and the IPv4 address is shared.
func renderIPv6(svc *corev1.Service, spec PublicDBServiceSpec) {
	singleStack := corev1.IPFamilyPolicySingleStack
	svc.Spec.IPFamilyPolicy = &singleStack
	svc.Spec.IPFamilies = []corev1.IPFamily{corev1.IPv6Protocol}
	svc.Annotations[metalLBLoadBalancerIPs] = spec.IPv6Address
	if spec.StandardPort > 0 && spec.StandardPort != spec.Port {
		svc.Spec.Ports = append(svc.Spec.Ports, corev1.ServicePort{
			Name:       servicePortName(spec) + "-std",
			Port:       int32(spec.StandardPort),
			TargetPort: intstr.FromInt(serviceTargetPort(spec)),
			Protocol:   corev1.ProtocolTCP,
		})
	}
}
