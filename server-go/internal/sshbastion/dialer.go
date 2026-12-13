package sshbastion

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
)

// The bastion's own check of a grant's address (EXC-966 section 3.4), the
// second layer after the control plane's lookup. The bastion has no
// Kubernetes token, so it cannot ask who owns a Service; it trusts only a
// name that is one database Service in the namespace of the project the
// grant names, resolves that name once and dials the one address it got.

const (
	serviceDomainSuffix = ".svc.cluster.local"
	// Kubernetes allows a Service range of at most 20 host bits.
	minServicePrefixV4 = 12
	minServicePrefixV6 = 108
)

var (
	projectIDShape = regexp.MustCompile(`^proj-[a-z0-9]{10}$`)
	dnsLabel       = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

	// serviceShapes is the one Service name each (engine, port) may use:
	// the CNPG read-write Service, the MOCO primary and the DocumentDB gateway.
	serviceShapes = map[engineAndPort]*regexp.Regexp{
		{"postgres", 5432}:    regexp.MustCompile(`^[a-z0-9-]+-postgres-rw$`),
		{"mysql", 3306}:       regexp.MustCompile(`^moco-[a-z0-9-]+-mysql-primary$`),
		{"documentdb", 10260}: regexp.MustCompile(`^[a-z0-9-]+-documentdb$`),
	}

	errNotAServiceTarget = errors.New("grant address is not the project's database service")
	errServiceAddress    = errors.New("service name did not resolve to one address in the service range")
)

type engineAndPort struct {
	engine string
	port   int
}

// Resolver looks a name up; net.DefaultResolver is one.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// ServiceDialerConfig is the cluster's Service range and the resolver to use
// (the system one when nil).
type ServiceDialerConfig struct {
	ServiceCIDRs []netip.Prefix
	Resolver     Resolver
}

// ServiceDialer connects a grant to its project's database Service.
type ServiceDialer struct {
	ranges   []netip.Prefix
	resolver Resolver
	dial     func(ctx context.Context, network, addr string) (net.Conn, error)
}

// serviceTarget is a grant address that passed the shape check.
type serviceTarget struct {
	host string
	port int
}

// NewServiceDialer refuses a missing Service range and one that could not be
// a cluster's: not private, or wider than Kubernetes allows.
func NewServiceDialer(cfg ServiceDialerConfig) (*ServiceDialer, error) {
	if len(cfg.ServiceCIDRs) == 0 {
		return nil, errors.New("sshbastion: the cluster service range is required")
	}
	ranges := make([]netip.Prefix, 0, len(cfg.ServiceCIDRs))
	for _, prefix := range cfg.ServiceCIDRs {
		if !plausibleServiceRange(prefix) {
			return nil, fmt.Errorf("sshbastion: %q is not a private service range", prefix.String())
		}
		ranges = append(ranges, prefix.Masked())
	}
	resolver := cfg.Resolver
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	var dialer net.Dialer
	return &ServiceDialer{ranges: ranges, resolver: resolver, dial: dialer.DialContext}, nil
}

func plausibleServiceRange(prefix netip.Prefix) bool {
	if !prefix.IsValid() {
		return false
	}
	// Judge the range as it will be stored: its first and last address, so a
	// private-looking address with host bits cannot widen into a public block.
	masked := prefix.Masked()
	if !masked.Addr().IsPrivate() || !lastAddr(masked).IsPrivate() {
		return false
	}
	if prefix.Addr().Is4() {
		return prefix.Bits() >= minServicePrefixV4
	}
	return prefix.Bits() >= minServicePrefixV6
}

// lastAddr is the highest address of an already masked prefix.
func lastAddr(prefix netip.Prefix) netip.Addr {
	bytes := prefix.Addr().AsSlice()
	for bit := prefix.Bits(); bit < len(bytes)*8; bit++ {
		bytes[bit/8] |= 0x80 >> (bit % 8)
	}
	last, _ := netip.AddrFromSlice(bytes)
	return last
}

// Dial checks the grant's address, resolves it once and dials the single
// address it resolved to, which must be in the Service range. The name is
// never handed to the dialer, so nothing resolves it a second time.
func (d *ServiceDialer) Dial(ctx context.Context, grant Grant) (net.Conn, error) {
	target, ok := checkServiceTarget(grant)
	if !ok {
		return nil, errNotAServiceTarget
	}
	addrs, err := d.resolver.LookupNetIP(ctx, "ip", target.host+".")
	if err != nil {
		return nil, errServiceAddress
	}
	addr, ok := d.oneServiceAddress(addrs)
	if !ok {
		return nil, errServiceAddress
	}
	return d.dial(ctx, "tcp", net.JoinHostPort(addr.String(), strconv.Itoa(target.port)))
}

// checkServiceTarget accepts only "<service>.<org>-<projectId>.svc.cluster.local"
// on the engine's own port, with the Service name that engine and port use.
func checkServiceTarget(grant Grant) (serviceTarget, bool) {
	shape, known := serviceShapes[engineAndPort{grant.Engine, grant.InternalPort}]
	host := grant.InternalHost
	if !grant.Allow || !known || !projectIDShape.MatchString(grant.ProjectID) {
		return serviceTarget{}, false
	}
	rest, ok := strings.CutSuffix(host, serviceDomainSuffix)
	if !ok {
		return serviceTarget{}, false
	}
	service, namespace, ok := strings.Cut(rest, ".")
	if !ok || !dnsLabel.MatchString(service) || !dnsLabel.MatchString(namespace) || !shape.MatchString(service) {
		return serviceTarget{}, false
	}
	org, ok := strings.CutSuffix(namespace, "-"+grant.ProjectID)
	if !ok || org == "" {
		return serviceTarget{}, false
	}
	return serviceTarget{host: host, port: grant.InternalPort}, true
}

// oneServiceAddress picks one address family, the family of the first
// configured range when the answer has it (a dual-stack Service answers both),
// and returns that family's single distinct address when it lies in the
// Service range. No address at all is in no range.
func (d *ServiceDialer) oneServiceAddress(addrs []netip.Addr) (netip.Addr, bool) {
	preferV4 := d.ranges[0].Addr().Is4()
	var same, other []netip.Addr
	for _, addr := range addrs {
		addr = addr.Unmap()
		if addr.Is4() == preferV4 {
			same = append(same, addr)
		} else {
			other = append(other, addr)
		}
	}
	chosen := same
	if len(chosen) == 0 {
		chosen = other
	}
	var found netip.Addr
	for _, addr := range chosen {
		if found.IsValid() && addr != found {
			return netip.Addr{}, false
		}
		found = addr
	}
	// The ranges are private, so a loopback, link-local or unspecified
	// address is never inside one.
	for _, prefix := range d.ranges {
		if prefix.Contains(found) {
			return found, true
		}
	}
	return netip.Addr{}, false
}
