package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/netip"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Each public database gets an IPv6 address of its own (EXC-925), behind the
// dbipv6 flag. Its IPv4 Services stay exactly as they are; beside each one is a
// single-stack IPv6 Service on the database's /128, answering on the project's
// port and on the protocol's standard one. The name's AAAA record is written
// only after that Service reads back its address, and the name gets its own A
// record first, because an AAAA at a name ends the wildcard A for it.

// ipv6ServiceSuffix names a database's IPv6 Service beside its IPv4 one.
const ipv6ServiceSuffix = "-v6"

// mongoStandardPort is the MongoDB default, answered on the gateway's IPv6 Service.
const mongoStandardPort = 27017

const (
	defaultIPv6AddressTimeout = 30 * time.Second
	defaultIPv6AddressPoll    = 500 * time.Millisecond
)

var (
	// ErrDBIPv6Unavailable is the flag on without what it needs; the missing
	// piece is logged, never shown to a customer.
	ErrDBIPv6Unavailable = errors.New("IPv6 addresses for databases are not available on this platform right now")
	// ErrDBIPv6NotObserved is a Service or record that did not read back as asked.
	ErrDBIPv6NotObserved = errors.New("the database's IPv6 address was not confirmed; retry to continue")
)

// DBIPv6Records writes the name's own A and AAAA records (internal/dbdns).
type DBIPv6Records interface {
	DBHostRecords
	PointHostIPv6(ctx context.Context, host, address string) error
	ClearHostIPv6(ctx context.Context, host string) error
}

// DBIPv6Config wires IPv6 per database. A nil DNS, an unset Range or an empty
// MetalLBPool leaves the flag unable to do anything but refuse.
type DBIPv6Config struct {
	Store       storage.DBIPv6AddressStore
	Range       domain.DBIPv6Range
	MetalLBPool string
	DNS         DBIPv6Records
	Flags       features.Flags
}

type dbIPv6 struct {
	config         DBIPv6Config
	addressTimeout time.Duration
	addressPoll    time.Duration
}

// UseIPv6 wires IPv6 per database; without it nothing about a Service changes.
func (s *DBEndpointService) UseIPv6(config DBIPv6Config) {
	s.ipv6 = &dbIPv6{config: config, addressTimeout: defaultIPv6AddressTimeout, addressPoll: defaultIPv6AddressPoll}
}

func (s *DBEndpointService) ipv6On(ctx context.Context) bool {
	return s.ipv6 != nil && s.ipv6.config.Store != nil && features.Enabled(ctx, s.ipv6.config.Flags, features.DBIPv6)
}

// unavailable names what is missing for the flag to work; nil when nothing is.
func (d *dbIPv6) unavailable() error {
	switch {
	case !d.config.Range.Configured() || d.config.MetalLBPool == "":
		return errors.New("no IPv6 range is configured (EXCALIBASE_DB_IPV6_PREFIX, _POOL, _NODE_ADDRESSES, _METALLB_POOL)")
	case d.config.DNS == nil:
		return errors.New("no DNS token is configured (EXCALIBASE_DB_ISOLATION_DNS_TOKEN), so the AAAA record cannot be written")
	default:
		return nil
	}
}

// allocateIPv6 takes the project's address before any Service is rendered, so
// a refusal leaves nothing half-published. Flag off: none, and any address
// still held from before is retired.
func (s *DBEndpointService) allocateIPv6(ctx context.Context, inst *domain.DatabaseInstance) (string, error) {
	if s.ipv6 == nil {
		return "", nil
	}
	if !s.ipv6On(ctx) {
		return "", s.retireIPv6(ctx, inst)
	}
	if reason := s.ipv6.unavailable(); reason != nil {
		log.Printf("ERROR: IPv6 for %s refused: %v", inst.ProjectID, reason)
		return "", ErrDBIPv6Unavailable
	}
	address, err := s.ipv6.config.Store.AllocateDatabaseIPv6(ctx, inst.ProjectID, s.ipv6.config.Range, s.quarantine)
	if err != nil {
		return "", fmt.Errorf("allocate the database's IPv6 address: %w", err)
	}
	return address.String(), nil
}

// publishIPv6 renders the IPv6 Services, confirms their address and source
// ranges, then writes the name's records.
func (s *DBEndpointService) publishIPv6(ctx context.Context, inst *domain.DatabaseInstance, address string, port, mongoPort int, policy sourcePolicy) error {
	if address == "" {
		return nil
	}
	for _, spec := range s.ipv6Specs(inst, address, port, mongoPort, policy) {
		if err := s.ensureIPv6Service(ctx, inst.Namespace, spec); err != nil {
			return err
		}
		if err := s.awaitIPv6Address(ctx, inst.Namespace, spec.Name, address); err != nil {
			return err
		}
	}
	return s.writeIPv6Records(ctx, inst, address)
}

// ipv6Specs mirrors each IPv4 Service onto the database's own address. Each
// family admits only its own sources; see domain.DBIPv6ServiceSourceRanges.
func (s *DBEndpointService) ipv6Specs(inst *domain.DatabaseInstance, address string, port, mongoPort int, policy sourcePolicy) []k8s.PublicDBServiceSpec {
	specs := s.publicSpecs(inst, port, mongoPort)
	for i := range specs {
		specs[i].Name += ipv6ServiceSuffix
		specs[i].AddressPool = s.ipv6.config.MetalLBPool
		specs[i].SharedIPKey = inst.ProjectID + ipv6ServiceSuffix
		specs[i].IPv6Address = address
		specs[i].StandardPort = standardPort(specs[i])
		specs[i].SourceRanges = domain.DBIPv6ServiceSourceRanges(policy.ranges, policy.enforced)
		specs[i].NoNodePorts = policy.noNodePorts
	}
	return specs
}

// standardPort is the protocol's usual port, told apart by the pod port the Service forwards to.
func standardPort(spec k8s.PublicDBServiceSpec) int {
	switch spec.TargetPort {
	case config.DocumentDBGatewayPort:
		return mongoStandardPort
	case mysqlPort:
		return mysqlPort
	default:
		return postgresPort
	}
}

// ensureIPv6Service creates the Service and reads back that it exists and
// carries exactly the ranges asked for: a closed family is confirmed closed.
func (s *DBEndpointService) ensureIPv6Service(ctx context.Context, namespace string, spec k8s.PublicDBServiceSpec) error {
	if err := s.kube.EnsurePublicDBService(ctx, namespace, spec); err != nil {
		return fmt.Errorf("publish the database's IPv6 address: %w", err)
	}
	exists, err := s.kube.PublicDBServiceExists(ctx, namespace, spec.Name)
	if err != nil {
		return fmt.Errorf("confirm the database's IPv6 address: %w", err)
	}
	if !exists {
		return ErrDBEndpointNotObserved
	}
	return s.confirmSourceRanges(ctx, namespace, spec)
}

// awaitIPv6Address waits until MetalLB has given the Service the address.
func (s *DBEndpointService) awaitIPv6Address(ctx context.Context, namespace, name, want string) error {
	return s.awaitServiceAddress(ctx, namespace, name, func(got string) bool { return sameAddress(got, want) })
}

func (s *DBEndpointService) awaitServiceAddress(ctx context.Context, namespace, name string, done func(string) bool) error {
	deadline := time.Now().Add(s.ipv6.addressTimeout)
	for {
		got, err := s.kube.PublicDBServiceAddress(ctx, namespace, name)
		if err != nil {
			return fmt.Errorf("read the address of %s: %w", name, err)
		}
		if done(got) {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%w: %s answers on %q", ErrDBIPv6NotObserved, name, got)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(s.ipv6.addressPoll):
		}
	}
}

func sameAddress(got, want string) bool {
	left, err := netip.ParseAddr(got)
	if err != nil {
		return false
	}
	right, err := netip.ParseAddr(want)
	return err == nil && left == right
}
