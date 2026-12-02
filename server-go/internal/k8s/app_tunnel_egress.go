package k8s

import (
	"strconv"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

const (
	// cloudflareTunnelPort is where cloudflared dials Cloudflare's edge, over QUIC (UDP) or HTTP/2 (TCP).
	cloudflareTunnelPort = 7844
	// documentDBGatewayPort is the Mongo wire protocol of a DocumentDB project's CNPG pod.
	documentDBGatewayPort = 10260
)

// cloudflareTunnelCIDRs are region1 and region2.v2.argotunnel.com, from
// Cloudflare's "Tunnel with firewall" page; every range is Cloudflare's own.
var cloudflareTunnelCIDRs = []string{"198.41.192.0/24", "198.41.200.0/24", "2606:4700:a0::/48", "2606:4700:a8::/48"} //NOSONAR

// tunnelPolicySpec fences the Cloudflare Tunnel connector (EXC-926): DNS, the
// project's own databases and Cloudflare's tunnel edge, nothing else. The
// sibling-app denies win over the project's private network, so a tunnel can
// never front another app of the project.
func tunnelPolicySpec(app *apphost.App, extraDenyCIDRs []string) ciliumPolicySpec {
	siblings := []metav1.LabelSelector{{MatchLabels: map[string]string{componentLabelKey: appComponentLabel}}}
	return ciliumPolicySpec{
		EndpointSelector: metav1.LabelSelector{MatchLabels: appSelectorLabels(app)},
		Egress:           []ciliumEgressRule{appDNSRule(), tunnelDatabaseRule(), appOwnMySQLRule(), cloudflareTunnelRule()},
		EgressDeny:       []ciliumEgressRule{appDeniedRangesRule(extraDenyCIDRs), {ToEndpoints: siblings}},
		IngressDeny:      []ciliumIngressRule{{FromEndpoints: siblings}},
	}
}

func tunnelDatabaseRule() ciliumEgressRule {
	return ciliumEgressRule{
		ToEndpoints: []metav1.LabelSelector{{MatchLabels: databasePodLabels()}},
		ToPorts: []ciliumPortRule{{Ports: []ciliumPort{
			{Port: strconv.Itoa(postgresPortNumber), Protocol: protocolTCP},
			{Port: strconv.Itoa(documentDBGatewayPort), Protocol: protocolTCP},
		}}},
	}
}

func cloudflareTunnelRule() ciliumEgressRule {
	cidrs := make([]ciliumCIDRRule, 0, len(cloudflareTunnelCIDRs))
	for _, cidr := range cloudflareTunnelCIDRs {
		cidrs = append(cidrs, ciliumCIDRRule{CIDR: cidr})
	}
	port := strconv.Itoa(cloudflareTunnelPort)
	return ciliumEgressRule{
		ToCIDRSet: cidrs,
		ToPorts:   []ciliumPortRule{{Ports: []ciliumPort{{Port: port, Protocol: protocolTCP}, {Port: port, Protocol: protocolUDP}}}},
	}
}
