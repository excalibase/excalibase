package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/netip"
	"sync"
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
	// HostRecordCurrent and HostIPv6RecordCurrent say whether the record is
	// exactly as written: the address, the short TTL, not proxied.
	HostRecordCurrent(ctx context.Context, host, address string) (bool, error)
	HostIPv6RecordCurrent(ctx context.Context, host, address string) (bool, error)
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
	// warned holds the projects whose missing DNS client was already logged.
	warned         sync.Map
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
// still held from before is retired. While the database is isolated its IPv6
// Services and AAAA are withdrawn and the address stays held (EXC-921); that
// withdraw fails closed, whatever the caller, and needs no DNS to take the
// Services down.
//
// strict is the customer's own enable: a refusal is returned. Every other
// publish (resume, allow-list, ban, isolation) keeps rendering IPv4 when IPv6
// cannot be set up, and logs why.
func (s *DBEndpointService) allocateIPv6(ctx context.Context, inst *domain.DatabaseInstance, strict bool) (string, error) {
	if s.ipv6 == nil {
		return "", nil
	}
	if !s.ipv6On(ctx) {
		return "", s.retireIPv6(ctx, inst)
	}
	isolated, err := s.isolated(ctx, inst.ProjectID)
	if err != nil {
		return "", err
	}
	if isolated {
		return "", s.suspendIPv6(ctx, inst)
	}
	address, err := s.allocateIPv6Address(ctx, inst)
	if err != nil && !strict {
		log.Printf("ERROR: IPv6 for %s skipped, IPv4 is published: %v", inst.ProjectID, err)
		return "", nil
	}
	return address, err
}

func (s *DBEndpointService) allocateIPv6Address(ctx context.Context, inst *domain.DatabaseInstance) (string, error) {
	if reason := s.ipv6.unavailable(); reason != nil {
		log.Printf("ERROR: IPv6 for %s refused: %v", inst.ProjectID, reason)
		return "", ErrDBIPv6Unavailable
	}
	address, err := s.ipv6.config.Store.AllocateDatabaseIPv6(ctx, inst.ProjectID, s.ipv6.config.Range, s.quarantine)
	if errors.Is(err, domain.ErrDBIPv6Exhausted) {
		log.Printf("ERROR: IPv6 pool exhausted for %s: widen EXCALIBASE_DB_IPV6_POOL or wait for the quarantine to lapse", inst.ProjectID)
		return "", domain.ErrDBIPv6Exhausted
	}
	if err != nil {
		return "", fmt.Errorf("allocate the database's IPv6 address: %w", err)
	}
	return address.String(), nil
}

// publishIPv6 renders the IPv6 mirror of each IPv4 Service given (the primary
// ports and the read port), confirms their address and source ranges, then
// writes the name's records. Only the customer's enable fails on a records
// error: a ban or an allow-list is carried by the Services and must not be
// rolled back by DNS being down.
func (s *DBEndpointService) publishIPv6(ctx context.Context, inst *domain.DatabaseInstance, address string, specs []k8s.PublicDBServiceSpec, policy sourcePolicy, strict bool) error {
	if address == "" {
		return nil
	}
	if err := s.mirrorIPv6(ctx, inst, address, specs, policy); err != nil {
		return err
	}
	err := s.writeIPv6Records(ctx, inst, address)
	if err != nil && !strict {
		log.Printf("ERROR: the DNS records of %s were not written, the Services carry the change: %v", inst.ProjectID, err)
		return nil
	}
	return err
}

// mirrorIPv6 renders and confirms the IPv6 Service of each spec.
func (s *DBEndpointService) mirrorIPv6(ctx context.Context, inst *domain.DatabaseInstance, address string, specs []k8s.PublicDBServiceSpec, policy sourcePolicy) error {
	for _, spec := range s.ipv6Mirror(inst, address, specs, policy) {
		if err := s.ensureIPv6Service(ctx, inst.Namespace, spec); err != nil {
			return err
		}
		if err := s.awaitIPv6Address(ctx, inst.Namespace, spec.Name, address); err != nil {
			return err
		}
	}
	return nil
}

// publishReaderIPv6 mirrors the read port onto the database's IPv6 address
// when it holds one, so a client that tries IPv6 first is not left to hang.
func (s *DBEndpointService) publishReaderIPv6(ctx context.Context, inst *domain.DatabaseInstance, spec k8s.PublicDBServiceSpec, policy sourcePolicy) error {
	if !s.ipv6On(ctx) {
		return nil
	}
	isolated, err := s.isolated(ctx, inst.ProjectID)
	if err != nil || isolated {
		return err
	}
	address, err := s.heldIPv6(ctx, inst.ProjectID)
	if err != nil || address == "" {
		return err
	}
	return s.mirrorIPv6(ctx, inst, address, []k8s.PublicDBServiceSpec{spec}, policy)
}

// ipv6Mirror puts each IPv4 Service on the database's own address. Each
// family admits only its own sources; see domain.DBIPv6ServiceRendering. Only
// the primary Services also answer on the protocol's standard port: the read
// port keeps its own port, the standard one being the primary's.
func (s *DBEndpointService) ipv6Mirror(inst *domain.DatabaseInstance, address string, specs []k8s.PublicDBServiceSpec, policy sourcePolicy) []k8s.PublicDBServiceSpec {
	ranges, deny := domain.DBIPv6ServiceRendering(policy.ranges, policy.enforced, policy.deny)
	mirrored := make([]k8s.PublicDBServiceSpec, 0, len(specs))
	for _, spec := range specs {
		isReader := spec.Name == domain.DBReadAddressServiceName(inst.Infra, inst.DBType)
		spec.Name += ipv6ServiceSuffix
		spec.AddressPool = s.ipv6.config.MetalLBPool
		spec.SharedIPKey = publicServiceName(inst) + ipv6ServiceSuffix
		spec.IPv6Address = address
		spec.StandardPort = 0
		if !isReader {
			spec.StandardPort = standardPort(spec)
		}
		spec.SourceRanges, spec.DenySourceRanges = ranges, deny
		spec.NoNodePorts = policy.noNodePorts
		mirrored = append(mirrored, spec)
	}
	return mirrored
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
