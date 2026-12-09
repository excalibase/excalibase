package k8s

import (
	"fmt"
	"maps"
	"strconv"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/config"
)

// CiliumNetworkPolicyGVR: Cilium's format excludes nodes and the cluster by identity, not by an IP list.
var CiliumNetworkPolicyGVR = schema.GroupVersionResource{
	Group: "cilium.io", Version: "v2", Resource: "ciliumnetworkpolicies",
}

const (
	ciliumPolicyKind = "CiliumNetworkPolicy"
	// world excludes host, remote-node and kube-apiserver, which are entities of their own.
	worldEntity = "world"
	// hostEntity is the local node, where the kubelet's health probes come from.
	hostEntity      = "host"
	smtpPortNumber  = 25
	protocolTCP     = "TCP"
	protocolUDP     = "UDP"
	podNamespaceKey = "k8s:io.kubernetes.pod.namespace"
)

// appDeniedRanges are off-cluster addresses world still covers; link-local holds cloud metadata.
var appDeniedRanges = []string{
	"169.254.0.0/16", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10", //NOSONAR
	"127.0.0.0/8", "0.0.0.0/8", "224.0.0.0/4", "240.0.0.0/4", //NOSONAR
}

type ciliumPolicySpec struct {
	EndpointSelector metav1.LabelSelector `json:"endpointSelector"`
	Ingress          []ciliumIngressRule  `json:"ingress,omitempty"`
	IngressDeny      []ciliumIngressRule  `json:"ingressDeny,omitempty"`
	Egress           []ciliumEgressRule   `json:"egress,omitempty"`
	EgressDeny       []ciliumEgressRule   `json:"egressDeny,omitempty"`
}

type ciliumIngressRule struct {
	FromEndpoints []metav1.LabelSelector `json:"fromEndpoints,omitempty"`
	FromEntities  []string               `json:"fromEntities,omitempty"`
	ToPorts       []ciliumPortRule       `json:"toPorts,omitempty"`
}

type ciliumEgressRule struct {
	ToEndpoints []metav1.LabelSelector `json:"toEndpoints,omitempty"`
	ToEntities  []string               `json:"toEntities,omitempty"`
	ToCIDRSet   []ciliumCIDRRule       `json:"toCIDRSet,omitempty"`
	ToFQDNs     []ciliumFQDNSelector   `json:"toFQDNs,omitempty"`
	ToPorts     []ciliumPortRule       `json:"toPorts,omitempty"`
}

// ciliumFQDNSelector names a host exactly (matchName) or by a "*" pattern.
type ciliumFQDNSelector struct {
	MatchName    string `json:"matchName,omitempty"`
	MatchPattern string `json:"matchPattern,omitempty"`
}

// ciliumL7Rules sends a port's traffic through Cilium's proxy; DNS is the only kind used.
type ciliumL7Rules struct {
	DNS []ciliumFQDNSelector `json:"dns,omitempty"`
}

type ciliumCIDRRule struct {
	CIDR string `json:"cidr"`
}

type ciliumPortRule struct {
	Ports []ciliumPort   `json:"ports"`
	Rules *ciliumL7Rules `json:"rules,omitempty"`
}

type ciliumPort struct {
	Port     string `json:"port"`
	Protocol string `json:"protocol"`
}

// Cilium deny rules win over every allow, so the denied ranges hold even inside world.
// containerID, when set, also lets the app reach every database of its own
// project container, whichever namespace the database lives in.
func buildAppEgressPolicy(namespace string, app *apphost.App, extraDenyCIDRs []string, edge EdgePeer, containerID string) (*unstructured.Unstructured, error) {
	preview := app.PreviewOf != ""
	if app.Egress == apphost.EgressCloudflareTunnel {
		spec := tunnelPolicySpec(app, extraDenyCIDRs)
		// A preview never gets the container's other databases, whatever its record says.
		if !preview {
			spec.Egress = append(spec.Egress, appContainerDatabaseRules(containerID)...)
		}
		return newCiliumPolicy(namespace, AppEgressPolicyName(app.Name), app, spec)
	}
	allow := []ciliumEgressRule{appDNSRule()}
	// A preview never gets the project's database from its record's references; only the Admin's opt-in opens
	// the project's own Postgres, on its port and nothing else.
	if referencesDatabase(app) && !preview {
		allow = append(allow, appOwnDatabaseRule(), appOwnMySQLRule())
		allow = append(allow, appContainerDatabaseRules(containerID)...)
	}
	if preview && app.PreviewDatabase {
		allow = append(allow, appOwnDatabaseRule())
	}
	allow = append(allow, edge.ciliumEgressRules()...)
	allow = append(allow, ciliumEgressRule{ToEntities: []string{worldEntity}})
	deny := []ciliumEgressRule{appDeniedRangesRule(extraDenyCIDRs), appSMTPDenyRule()}
	if preview {
		deny = append(deny, previewProjectDenyFor(namespace, app))
	}
	spec := ciliumPolicySpec{
		EndpointSelector: metav1.LabelSelector{MatchLabels: appSelectorLabels(app)},
		Egress:           allow,
		EgressDeny:       deny,
	}
	return newCiliumPolicy(namespace, AppEgressPolicyName(app.Name), app, spec)
}

func newCiliumPolicy(namespace, name string, app *apphost.App, spec ciliumPolicySpec) (*unstructured.Unstructured, error) {
	content, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&spec)
	if err != nil {
		return nil, fmt.Errorf("%w: policy %s: %w", ErrRenderApp, name, err)
	}
	policy := &unstructured.Unstructured{Object: map[string]interface{}{"spec": content}}
	policy.SetAPIVersion(CiliumNetworkPolicyGVR.GroupVersion().String())
	policy.SetKind(ciliumPolicyKind)
	policy.SetName(name)
	policy.SetNamespace(namespace)
	policy.SetLabels(appLabels(app))
	return policy, nil
}

// appDNSRule allows kube-dns/CoreDNS only, on port 53.
func appDNSRule() ciliumEgressRule {
	return ciliumEgressRule{
		ToEndpoints: []metav1.LabelSelector{{MatchLabels: map[string]string{
			podNamespaceKey: "kube-system",
			"k8s:k8s-app":   "kube-dns",
		}}},
		ToPorts: []ciliumPortRule{{Ports: []ciliumPort{
			{Port: strconv.Itoa(dnsPortNumber), Protocol: protocolUDP},
			{Port: strconv.Itoa(dnsPortNumber), Protocol: protocolTCP},
		}}},
	}
}

// databasePodLabels select the project's own database pods (CNPG instances). A
// selector with no namespace label in a namespaced policy is this namespace
// only, and the label keeps out every other pod there listening on 5432.
func databasePodLabels() map[string]string {
	return map[string]string{cnpgPodRoleKey: cnpgInstanceRole}
}

const (
	cnpgPodRoleKey   = "cnpg.io/podRole"
	cnpgInstanceRole = "instance"
)

func appOwnDatabaseRule() ciliumEgressRule {
	return ciliumEgressRule{
		ToEndpoints: []metav1.LabelSelector{{MatchLabels: databasePodLabels()}},
		ToPorts:     []ciliumPortRule{{Ports: []ciliumPort{{Port: strconv.Itoa(postgresPortNumber), Protocol: protocolTCP}}}},
	}
}

// mysqlPodLabels select a MySQL project's database pods: MOCO's mysqld
// instances (ADR 0041). Only 3306 is opened to them.
func mysqlPodLabels() map[string]string {
	return map[string]string{"app.kubernetes.io/created-by": "moco", "app.kubernetes.io/name": "mysql"}
}

// containerNamespaceKey is how Cilium names a namespace label on a peer.
const containerNamespaceKey = "k8s:io.cilium.k8s.namespace.labels." + ContainerLabelKey

// appContainerDatabaseRules let an app reach the database pods of every
// namespace of its own project container. The peers are named by pod identity
// (namespace label plus database pod labels), never by address: a CIDR
// rule does not match a pod inside the cluster, only an identity selector does.
// A preview app (a pull request's unreviewed code) gets none of these rules.
func appContainerDatabaseRules(containerID string) []ciliumEgressRule {
	if containerID == "" {
		return nil
	}
	return []ciliumEgressRule{
		appContainerDatabaseRule(containerID, databasePodLabels(), cnpgDatabasePorts()...),
		appContainerDatabaseRule(containerID, mysqlPodLabels(), mysqlPortNumber),
	}
}

// cnpgDatabasePorts are what a CNPG instance serves its clients on: Postgres, and the DocumentDB gateway.
func cnpgDatabasePorts() []int {
	return []int{postgresPortNumber, config.DocumentDBGatewayPort}
}

func appContainerDatabaseRule(containerID string, podLabels map[string]string, ports ...int) ciliumEgressRule {
	selector := map[string]string{containerNamespaceKey: containerID}
	maps.Copy(selector, podLabels)
	opened := make([]ciliumPort, 0, len(ports))
	for _, port := range ports {
		opened = append(opened, ciliumPort{Port: strconv.Itoa(port), Protocol: protocolTCP})
	}
	return ciliumEgressRule{
		ToEndpoints: []metav1.LabelSelector{{MatchLabels: selector}},
		ToPorts:     []ciliumPortRule{{Ports: opened}},
	}
}

func appOwnMySQLRule() ciliumEgressRule {
	return ciliumEgressRule{
		ToEndpoints: []metav1.LabelSelector{{MatchLabels: mysqlPodLabels()}},
		ToPorts:     []ciliumPortRule{{Ports: []ciliumPort{{Port: strconv.Itoa(mysqlPortNumber), Protocol: protocolTCP}}}},
	}
}

func appDeniedRangesRule(extraDenyCIDRs []string) ciliumEgressRule {
	cidrs := make([]ciliumCIDRRule, 0, len(appDeniedRanges)+len(extraDenyCIDRs))
	for _, cidr := range append(append([]string{}, appDeniedRanges...), extraDenyCIDRs...) {
		cidrs = append(cidrs, ciliumCIDRRule{CIDR: cidr})
	}
	return ciliumEgressRule{ToCIDRSet: cidrs}
}

// appSMTPDenyRule keeps one tenant from getting the platform's IPs blacklisted for spam.
func appSMTPDenyRule() ciliumEgressRule {
	return ciliumEgressRule{
		ToEntities: []string{worldEntity},
		ToPorts:    []ciliumPortRule{{Ports: []ciliumPort{{Port: strconv.Itoa(smtpPortNumber), Protocol: protocolTCP}}}},
	}
}
