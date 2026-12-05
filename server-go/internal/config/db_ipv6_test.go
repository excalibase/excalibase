package config

import (
	"errors"
	"net/netip"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
)

const (
	ipv6Prefix      = "2001:db8:0:2a::/64"
	ipv6Pool        = "2001:db8:0:2a:db00::/72"
	ipv6Node        = "2001:db8:0:2a::1"
	ipv6MetalLBPool = "excalibase-db-edge-v6"
)

func fullDBIPv6() DBIPv6 {
	return DBIPv6{Prefix: ipv6Prefix, Pool: ipv6Pool, NodeAddresses: ipv6Node, MetalLBPool: ipv6MetalLBPool}
}

func TestLoad_DBIPv6IsUnsetByDefault(t *testing.T) {
	t.Setenv("CORS_ORIGINS", "https://app.test")
	if got := Load().DBIPv6; got != (DBIPv6{}) {
		t.Errorf("ipv6 = %+v, want nothing configured", got)
	}
}

func TestLoad_DBIPv6ReadsItsVariables(t *testing.T) {
	t.Setenv("CORS_ORIGINS", "https://app.test")
	t.Setenv("EXCALIBASE_DB_IPV6_PREFIX", " "+ipv6Prefix+" ")
	t.Setenv("EXCALIBASE_DB_IPV6_POOL", ipv6Pool)
	t.Setenv("EXCALIBASE_DB_IPV6_NODE_ADDRESSES", ipv6Node)
	t.Setenv("EXCALIBASE_DB_IPV6_METALLB_POOL", ipv6MetalLBPool)
	if got := Load().DBIPv6; got != fullDBIPv6() {
		t.Errorf("ipv6 = %+v", got)
	}
}

func TestDBIPv6_RangeParsesEveryNodeAddress(t *testing.T) {
	setting := fullDBIPv6()
	setting.NodeAddresses = ipv6Node + ", 2001:db8:0:2a:db00::7"
	got, err := setting.Range()
	if err != nil || !got.Configured() {
		t.Fatalf("range = %+v, %v", got, err)
	}
	if got.Contains(mustAddr(t, "2001:db8:0:2a:db00::7")) {
		t.Error("a node address in the pool must never be handed out")
	}
	unset, err := DBIPv6{}.Range()
	if err != nil || unset.Configured() {
		t.Fatalf("unset = %+v, %v", unset, err)
	}
}

func TestValidate_DBIPv6RefusesHalfASettingAndABadRange(t *testing.T) {
	bad := map[string]func(*DBIPv6){
		"no prefix":         func(s *DBIPv6) { s.Prefix = "" },
		"no pool":           func(s *DBIPv6) { s.Pool = "" },
		"no node addresses": func(s *DBIPv6) { s.NodeAddresses = "" },
		"no MetalLB pool":   func(s *DBIPv6) { s.MetalLBPool = "" },
		"a /56":             func(s *DBIPv6) { s.Prefix = "2001:db8:0:2a00::/56" },
		"pool outside":      func(s *DBIPv6) { s.Pool = "2001:db8:0:2b::/72" },
		"bad pool name":     func(s *DBIPv6) { s.MetalLBPool = "Not A Pool" },
		"empty node entry":  func(s *DBIPv6) { s.NodeAddresses = ipv6Node + ",," },
	}
	for name, breakIt := range bad {
		setting := fullDBIPv6()
		breakIt(&setting)
		if err := setting.validate(); err == nil {
			t.Errorf("%s: %+v accepted", name, setting)
		}
	}
	for _, setting := range []DBIPv6{{}, fullDBIPv6()} {
		if err := setting.validate(); err != nil {
			t.Errorf("%+v refused: %v", setting, err)
		}
	}
}

func TestValidate_ABadIPv6RangeRefusesBoot(t *testing.T) {
	t.Setenv("CORS_ORIGINS", "https://app.test")
	cfg := Load()
	cfg.DBIPv6 = fullDBIPv6()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("a full setting must validate: %v", err)
	}
	cfg.DBIPv6.Prefix = "2001:db8:0:2a::/80"
	if err := cfg.Validate(); !errors.Is(err, domain.ErrInvalidDBIPv6Range) {
		t.Errorf("boot accepted a /80: %v", err)
	}
}

func mustAddr(t *testing.T, text string) netip.Addr {
	t.Helper()
	addr, err := netip.ParseAddr(text)
	if err != nil {
		t.Fatal(err)
	}
	return addr
}

func TestDBIPv6RefusesToStartWithoutWhatItNeeds(t *testing.T) {
	on := []features.Feature{features.DBIPv6}
	withDNS := DBIsolation{DNSToken: "t", DNSZoneID: "0123456789abcdef0123456789abcdef"}
	tests := map[string]struct {
		cfg     AppConfig
		wantErr bool
	}{
		"flag on, nothing configured":     {AppConfig{ProvisionerMode: "k8s", DarkFeatures: on}, true},
		"flag on, range but no DNS token": {AppConfig{ProvisionerMode: "k8s", DarkFeatures: on, DBIPv6: fullDBIPv6()}, true},
		"flag on, DNS token but no range": {AppConfig{ProvisionerMode: "k8s", DarkFeatures: on, DBIsolation: withDNS}, true},
		"flag on, both":                   {AppConfig{ProvisionerMode: "k8s", DarkFeatures: on, DBIPv6: fullDBIPv6(), DBIsolation: withDNS}, false},
		"flag off, nothing configured":    {AppConfig{ProvisionerMode: "k8s"}, false},
		"flag on, single host":            {AppConfig{ProvisionerMode: "docker", DarkFeatures: on}, false},
	}
	for name, tc := range tests {
		err := tc.cfg.CheckDBIPv6()
		if (err != nil) != tc.wantErr {
			t.Errorf("%s: err = %v, want error %v", name, err, tc.wantErr)
		}
		if err != nil && !strings.Contains(err.Error(), "FEATURE_DBIPV6") {
			t.Errorf("%s: %v does not name the flag", name, err)
		}
	}
}
