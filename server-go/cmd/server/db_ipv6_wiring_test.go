package main

import (
	"context"
	"net/netip"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// ipv6OnlyStore holds addresses and nothing else.
type ipv6OnlyStore struct{}

func (ipv6OnlyStore) AllocateDatabaseIPv6(context.Context, string, domain.DBIPv6Range, time.Duration) (netip.Addr, error) {
	return netip.Addr{}, nil
}

func (ipv6OnlyStore) GetDatabaseIPv6(context.Context, string) (netip.Addr, bool, error) {
	return netip.Addr{}, false, nil
}

func (ipv6OnlyStore) ReleaseDatabaseIPv6(context.Context, string, time.Time) error { return nil }

func ipv6Config() config.AppConfig {
	return config.AppConfig{
		DBEndpointDomain: "db.excalibase.io",
		DBIPv6: config.DBIPv6{
			Prefix: "2001:db8:0:2a::/64", Pool: "2001:db8:0:2a:db00::/72",
			NodeAddresses: "2001:db8:0:2a::1", MetalLBPool: "excalibase-db-edge-v6",
		},
		DBIsolation: config.DBIsolation{DNSToken: "token", DNSZoneID: "0123456789abcdef0123456789abcdef"},
	}
}

func TestDBIPv6Config_CarriesTheRangePoolAndDNS(t *testing.T) {
	got, ok, err := dbIPv6Config(ipv6Config(), ipv6OnlyStore{})
	if err != nil || !ok {
		t.Fatalf("config = %v, %v", ok, err)
	}
	if !got.Range.Configured() || got.MetalLBPool != "excalibase-db-edge-v6" || got.DNS == nil || got.Store == nil || got.Flags == nil {
		t.Fatalf("config = %+v", got)
	}
}

func TestDBIPv6Config_NoTokenMeansNoDNSClient(t *testing.T) {
	cfg := ipv6Config()
	cfg.DBIsolation = config.DBIsolation{}
	got, ok, err := dbIPv6Config(cfg, ipv6OnlyStore{})
	if err != nil || !ok || got.DNS != nil {
		t.Fatalf("a missing token must leave DNS nil (an interface holding a nil pointer would not be): %+v, %v", got.DNS, err)
	}
}

func TestDBIPv6Config_AStoreWithoutAddressesWiresNothing(t *testing.T) {
	if _, ok, err := dbIPv6Config(ipv6Config(), struct{}{}); ok || err != nil {
		t.Fatalf("ok = %v, %v", ok, err)
	}
}

func TestDBIPv6Config_ABadRangeIsAnError(t *testing.T) {
	cfg := ipv6Config()
	cfg.DBIPv6.Prefix = "2001:db8:0:2a::/80"
	if _, _, err := dbIPv6Config(cfg, ipv6OnlyStore{}); err == nil {
		t.Fatal("a bad range must refuse to wire")
	}
}
