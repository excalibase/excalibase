package config

import (
	"fmt"
	"net/netip"
	"os"
	"regexp"
	"strings"
)

// DBIsolation is what moving a database under attack to its own address needs
// (EXC-921): the MetalLB pool that holds the quarantine address, that address,
// and a Cloudflare token scoped to Zone:DNS:Edit on the platform zone for the
// per-project record. Each half is optional; without both the admin action is
// refused with the reason, never attempted. DNSToken is a secret.
type DBIsolation struct {
	Pool      string
	Address   string
	DNSToken  string
	DNSZoneID string
}

var (
	metalLBPoolName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	cloudflareZone  = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

func loadDBIsolation() DBIsolation {
	return DBIsolation{
		Pool:      strings.TrimSpace(os.Getenv("EXCALIBASE_DB_ISOLATION_POOL")),
		Address:   strings.TrimSpace(os.Getenv("EXCALIBASE_DB_ISOLATION_ADDRESS")),
		DNSToken:  strings.TrimSpace(os.Getenv("EXCALIBASE_DB_ISOLATION_DNS_TOKEN")),
		DNSZoneID: strings.TrimSpace(os.Getenv("EXCALIBASE_DB_ISOLATION_DNS_ZONE_ID")),
	}
}

// PoolConfigured reports whether there is a quarantine pool to move Services to.
func (d DBIsolation) PoolConfigured() bool { return d.Pool != "" && d.Address != "" }

// DNSConfigured reports whether the per-project record can be written.
func (d DBIsolation) DNSConfigured() bool { return d.DNSToken != "" && d.DNSZoneID != "" }

// validate refuses half a setting: a pool without its address could not be
// read back, and a token without its zone could not be scoped.
func (d DBIsolation) validate() error {
	if (d.Pool == "") != (d.Address == "") {
		return fmt.Errorf("EXCALIBASE_DB_ISOLATION_POOL and EXCALIBASE_DB_ISOLATION_ADDRESS are set together or not at all")
	}
	if d.Pool != "" && !metalLBPoolName.MatchString(d.Pool) {
		return fmt.Errorf("EXCALIBASE_DB_ISOLATION_POOL: %q is not a MetalLB pool name", d.Pool)
	}
	if d.Address != "" {
		address, err := netip.ParseAddr(d.Address)
		if err != nil || !address.Is4() || address.IsUnspecified() {
			return fmt.Errorf("EXCALIBASE_DB_ISOLATION_ADDRESS: %q is not one IPv4 address", d.Address)
		}
	}
	if (d.DNSToken == "") != (d.DNSZoneID == "") {
		return fmt.Errorf("EXCALIBASE_DB_ISOLATION_DNS_TOKEN and EXCALIBASE_DB_ISOLATION_DNS_ZONE_ID are set together or not at all")
	}
	if d.DNSZoneID != "" && !cloudflareZone.MatchString(d.DNSZoneID) {
		return fmt.Errorf("EXCALIBASE_DB_ISOLATION_DNS_ZONE_ID is not a Cloudflare zone id")
	}
	return nil
}
