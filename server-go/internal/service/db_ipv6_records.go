package service

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// writeIPv6Records points the name at the database's addresses. On the shared
// address the name gets an A record of its own first; while the database is
// isolated its A record is the isolation's (EXC-921) and is left alone.
func (s *DBEndpointService) writeIPv6Records(ctx context.Context, inst *domain.DatabaseInstance, address string) error {
	host, err := domain.DBEndpointHost(inst.ProjectID, s.domainSuffix)
	if err != nil {
		return err
	}
	dns := s.ipv6.config.DNS
	isolated, err := s.isolated(ctx, inst.ProjectID)
	if err != nil {
		return err
	}
	if !isolated {
		if err := s.pointOwnARecord(ctx, inst, host); err != nil {
			return err
		}
	}
	if current, err := dns.HostIPv6RecordCurrent(ctx, host, address); err == nil && current {
		return nil
	}
	if err := dns.PointHostIPv6(ctx, host, address); err != nil {
		return fmt.Errorf("point %s at its IPv6 address: %w", host, err)
	}
	got, err := dns.HostIPv6Address(ctx, host)
	if err != nil {
		return fmt.Errorf("read back the AAAA record of %s: %w", host, err)
	}
	if !sameAddress(got, address) {
		return fmt.Errorf("%w: %s has AAAA %q, want %q", ErrDBIPv6NotObserved, host, got, address)
	}
	return nil
}

// pointOwnARecord gives the name an A record at the address its IPv4 Service
// answers on, read back from the Service and then from DNS. It waits for an
// address off the quarantine address, so a Service still moving back from an
// isolation never pins the name there.
func (s *DBEndpointService) pointOwnARecord(ctx context.Context, inst *domain.DatabaseInstance, host string) error {
	var ipv4 string
	err := s.awaitServiceAddress(ctx, inst.Namespace, publicServiceName(inst), func(got string) bool {
		ipv4 = got
		return got != "" && got != s.quarantineAddress
	})
	if err != nil {
		return err
	}
	dns := s.ipv6.config.DNS
	if current, err := dns.HostRecordCurrent(ctx, host, ipv4); err == nil && current {
		return nil
	}
	if err := dns.PointHost(ctx, host, ipv4); err != nil {
		return fmt.Errorf("point %s at its IPv4 address: %w", host, err)
	}
	got, err := dns.HostAddress(ctx, host)
	if err != nil {
		return fmt.Errorf("read back the A record of %s: %w", host, err)
	}
	if got != ipv4 {
		return fmt.Errorf("%w: %s has A %q, want %q", ErrDBIPv6NotObserved, host, got, ipv4)
	}
	return nil
}

func (s *DBEndpointService) isolated(ctx context.Context, projectID string) (bool, error) {
	if s.pools == nil {
		return false, nil
	}
	pool, err := s.pools.GetDatabaseAddressPool(ctx, projectID)
	if err != nil {
		return false, fmt.Errorf(readPoolFailed, err)
	}
	return pool == domain.DBAddressPoolQuarantine, nil
}

// heldIPv6 is the project's address, empty when it holds none or IPv6 is not wired.
func (s *DBEndpointService) heldIPv6(ctx context.Context, projectID string) (string, error) {
	if s.ipv6 == nil || s.ipv6.config.Store == nil {
		return "", nil
	}
	address, held, err := s.ipv6.config.Store.GetDatabaseIPv6(ctx, projectID)
	if err != nil || !held {
		return "", err
	}
	return address.String(), nil
}

// withdrawIPv6Services removes the IPv6 Services and confirms they are gone;
// the address and the records stay for the resume.
func (s *DBEndpointService) withdrawIPv6Services(ctx context.Context, inst *domain.DatabaseInstance) error {
	address, err := s.heldIPv6(ctx, inst.ProjectID)
	if err != nil || address == "" {
		return err
	}
	for _, name := range ipv6ServiceNames(inst) {
		if err := s.kube.DeletePublicDBService(ctx, inst.Namespace, name); err != nil {
			return fmt.Errorf("withdraw the database's IPv6 address: %w", err)
		}
		if err := s.awaitServiceGone(ctx, inst.Namespace, name); err != nil {
			return err
		}
	}
	return nil
}

// ipv6ServiceNames are every IPv6 Service the project can have.
func ipv6ServiceNames(inst *domain.DatabaseInstance) []string {
	names := []string{
		publicServiceName(inst) + ipv6ServiceSuffix,
		domain.DBReadAddressServiceName(inst.Infra, inst.DBType) + ipv6ServiceSuffix,
	}
	if inst.DocumentDB {
		names = append(names, domain.DBEndpointMongoServiceName(inst.Infra)+ipv6ServiceSuffix)
	}
	return names
}

// retireIPv6 takes the database off IPv6: Services, then records, then the
// address into quarantine. Without a DNS client the records cannot be
// cleared, so the address stays held and is never reissued under them.
func (s *DBEndpointService) retireIPv6(ctx context.Context, inst *domain.DatabaseInstance) error {
	address, err := s.heldIPv6(ctx, inst.ProjectID)
	if err != nil || address == "" {
		return err
	}
	if err := s.withdrawIPv6Services(ctx, inst); err != nil {
		return err
	}
	if s.ipv6.config.DNS == nil {
		s.ipv6.warnNoDNS(inst.ProjectID, address)
		return nil
	}
	if err := s.clearIPv6Records(ctx, inst); err != nil {
		return err
	}
	return s.ipv6.config.Store.ReleaseDatabaseIPv6(ctx, inst.ProjectID, time.Now())
}

// warnNoDNS says once per project that its IPv6 address cannot be released.
func (d *dbIPv6) warnNoDNS(projectID, address string) {
	if _, seen := d.warned.LoadOrStore(projectID, true); !seen {
		log.Printf("WARN: %s keeps IPv6 %s: no DNS client to remove its records with", projectID, address)
	}
}

// suspendIPv6 takes the database's IPv6 Services and AAAA down while it is
// isolated, keeping its address held for the restore (EXC-921).
func (s *DBEndpointService) suspendIPv6(ctx context.Context, inst *domain.DatabaseInstance) error {
	address, err := s.heldIPv6(ctx, inst.ProjectID)
	if err != nil || address == "" {
		return err
	}
	if err := s.withdrawIPv6Services(ctx, inst); err != nil {
		return err
	}
	if s.ipv6.config.DNS == nil {
		s.ipv6.warnNoDNS(inst.ProjectID, address)
		return nil
	}
	host, err := domain.DBEndpointHost(inst.ProjectID, s.domainSuffix)
	if err != nil {
		return err
	}
	dns := s.ipv6.config.DNS
	// A record that is already gone needs no clear; one that is up and cannot
	// be cleared fails closed, as does one that cannot be read.
	if present, err := dns.HostIPv6Address(ctx, host); err == nil && present == "" {
		return nil
	}
	if err := dns.ClearHostIPv6(ctx, host); err != nil {
		return fmt.Errorf("remove the AAAA record of %s: %w", host, err)
	}
	return nil
}

// clearIPv6Records removes the AAAA record, then the name's own A record
// unless the isolation owns it, so the name falls back to the wildcard.
func (s *DBEndpointService) clearIPv6Records(ctx context.Context, inst *domain.DatabaseInstance) error {
	host, err := domain.DBEndpointHost(inst.ProjectID, s.domainSuffix)
	if err != nil {
		return err
	}
	dns := s.ipv6.config.DNS
	if err := dns.ClearHostIPv6(ctx, host); err != nil {
		return fmt.Errorf("remove the AAAA record of %s: %w", host, err)
	}
	isolated, err := s.isolated(ctx, inst.ProjectID)
	if err != nil || isolated {
		return err
	}
	if err := dns.ClearHost(ctx, host); err != nil {
		return fmt.Errorf("remove the A record of %s: %w", host, err)
	}
	return nil
}

// addIPv6View shows the database's IPv6 address while the flag is on.
func (s *DBEndpointService) addIPv6View(ctx context.Context, inst *domain.DatabaseInstance, view *DBEndpointView) error {
	if !s.ipv6On(ctx) {
		return nil
	}
	address, err := s.heldIPv6(ctx, inst.ProjectID)
	view.IPv6Address = address
	return err
}
