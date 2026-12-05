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
// per-project record. The quarantine pool must be autoAssign: false in MetalLB. Each half is optional; without both the admin action is
// refused with the reason, never attempted. DNSToken is a secret.
type DBIsolation struct {
	Pool    string
	Address string
	// DefaultPool is the pool every other database sits on. It is named on
	// every Service once isolation is configured: MetalLB moves a Service back
	// only when its annotation names a different pool than the one it holds.
	DefaultPool string
	DNSToken    string
	DNSZoneID   string
}

var (
	metalLBPoolName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	cloudflareZone  = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

func loadDBIsolation() DBIsolation {
	return DBIsolation{
		Pool:        strings.TrimSpace(os.Getenv("EXCALIBASE_DB_ISOLATION_POOL")),
		Address:     strings.TrimSpace(os.Getenv("EXCALIBASE_DB_ISOLATION_ADDRESS")),
		DefaultPool: strings.TrimSpace(os.Getenv("EXCALIBASE_DB_ISOLATION_DEFAULT_POOL")),
		DNSToken:    strings.TrimSpace(os.Getenv("EXCALIBASE_DB_ISOLATION_DNS_TOKEN")),
		DNSZoneID:   strings.TrimSpace(os.Getenv("EXCALIBASE_DB_ISOLATION_DNS_ZONE_ID")),
	}
}

// PoolConfigured reports whether there is a quarantine pool to move Services to.
func (d DBIsolation) PoolConfigured() bool { return d.Pool != "" && d.Address != "" }

// DNSConfigured reports whether the per-project record can be written.
func (d DBIsolation) DNSConfigured() bool { return d.DNSToken != "" && d.DNSZoneID != "" }

// validate refuses half a setting: a pool without its address could not be
// read back, and a token without its zone could not be scoped.
func (d DBIsolation) validate() error {
	if (d.Pool == "") != (d.Address == "") || (d.Pool == "") != (d.DefaultPool == "") {
		return fmt.Errorf("EXCALIBASE_DB_ISOLATION_POOL, EXCALIBASE_DB_ISOLATION_ADDRESS and EXCALIBASE_DB_ISOLATION_DEFAULT_POOL are set together or not at all")
	}
	if d.DefaultPool != "" && (!metalLBPoolName.MatchString(d.DefaultPool) || d.DefaultPool == d.Pool) {
		return fmt.Errorf("EXCALIBASE_DB_ISOLATION_DEFAULT_POOL: %q is not a MetalLB pool name other than the quarantine pool", d.DefaultPool)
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
