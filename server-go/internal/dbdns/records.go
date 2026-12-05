// Package dbdns writes the per-project DNS record that points an isolated
// database's name at the quarantine address (EXC-921). A record for one name
// wins over the wildcard every other project resolves through, and removing it
// sends the name back to the wildcard.
package dbdns

import (
	"context"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/cfworkers"
)

// RecordTTL is short so clients follow a move within a minute.
const RecordTTL = 60

const recordTypeA = "A"

// projectLabel is one lower-case DNS label, which every project id is.
var projectLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// ErrOutsideZone refuses any name but "<project>.<suffix>": the wildcard and
// every other name in the zone are never written.
var ErrOutsideZone = errors.New("the name is not a project's database name under the configured suffix")

// ErrForeignRecord refuses a name that holds a record of another type, which
// someone made by hand and this client does not own.
var ErrForeignRecord = errors.New("the name holds a DNS record this platform did not write")

// ZoneAPI is the slice of the Cloudflare zone API the records need.
type ZoneAPI interface {
	DNSRecords(ctx context.Context, name string) ([]cfworkers.DNSRecord, error)
	CreateDNSRecordWithTTL(ctx context.Context, record cfworkers.DNSRecord, ttl int) (cfworkers.DNSRecord, error)
	UpdateDNSRecord(ctx context.Context, id string, record cfworkers.DNSRecord) (cfworkers.DNSRecord, error)
	DeleteDNSRecord(ctx context.Context, id string) error
}

// Records points project database names at an address and back.
type Records struct {
	zone   ZoneAPI
	suffix string
}

func New(zone ZoneAPI, suffix string) (*Records, error) {
	suffix = strings.TrimSpace(suffix)
	if zone == nil || suffix == "" {
		return nil, errors.New("database DNS records need a zone client and the database name suffix")
	}
	return &Records{zone: zone, suffix: suffix}, nil
}

// PointHost makes host resolve to address alone.
func (r *Records) PointHost(ctx context.Context, host, address string) error {
	if parsed := net.ParseIP(address); parsed == nil || parsed.To4() == nil || strings.Contains(address, ":") {
		return fmt.Errorf("%q is not an IPv4 address", address)
	}
	existing, err := r.aRecords(ctx, host)
	if err != nil {
		return err
	}
	desired := cfworkers.DNSRecord{Type: recordTypeA, Name: host, Content: address, TTL: RecordTTL}
	if len(existing) == 0 {
		_, err := r.zone.CreateDNSRecordWithTTL(ctx, desired, RecordTTL)
		return err
	}
	first := existing[0]
	if first.Content != address || first.TTL != RecordTTL || first.Proxied {
		if _, err := r.zone.UpdateDNSRecord(ctx, first.ID, desired); err != nil {
			return err
		}
	}
	return r.deleteAll(ctx, existing[1:])
}

// HostAddress is the address host's own record points at, empty when it has none.
func (r *Records) HostAddress(ctx context.Context, host string) (string, error) {
	existing, err := r.aRecords(ctx, host)
	if err != nil {
		return "", err
	}
	switch len(existing) {
	case 0:
		return "", nil
	case 1:
		return existing[0].Content, nil
	default:
		return "", fmt.Errorf("%s has %d address records, not one", host, len(existing))
	}
}

// ClearHost removes host's own records, so it resolves through the wildcard again.
func (r *Records) ClearHost(ctx context.Context, host string) error {
	existing, err := r.aRecords(ctx, host)
	if err != nil {
		return err
	}
	return r.deleteAll(ctx, existing)
}

func (r *Records) deleteAll(ctx context.Context, records []cfworkers.DNSRecord) error {
	for _, record := range records {
		if err := r.zone.DeleteDNSRecord(ctx, record.ID); err != nil {
			return err
		}
	}
	return nil
}

// aRecords lists host's records, refusing a name outside the zone or one
// holding a record of another type.
func (r *Records) aRecords(ctx context.Context, host string) ([]cfworkers.DNSRecord, error) {
	if !r.inZone(host) {
		return nil, fmt.Errorf("%w: %q", ErrOutsideZone, host)
	}
	listed, err := r.zone.DNSRecords(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("list DNS records: %w", err)
	}
	for _, record := range listed {
		if record.Type != recordTypeA {
			return nil, fmt.Errorf("%w: %s %s", ErrForeignRecord, record.Type, host)
		}
	}
	return listed, nil
}

func (r *Records) inZone(host string) bool {
	label, found := strings.CutSuffix(host, "."+r.suffix)
	return found && projectLabel.MatchString(label)
}
