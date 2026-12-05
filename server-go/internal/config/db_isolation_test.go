package config

import "testing"

const (
	isolationZoneID = "0123456789abcdef0123456789abcdef"
	isolationPool   = "excalibase-db-quarantine"
	isolationIPv4   = "203.0.113.20"
	defaultPool     = "excalibase-db-default"
)

func TestLoad_DBIsolationIsUnsetByDefault(t *testing.T) {
	t.Setenv("CORS_ORIGINS", "https://app.test")
	if got := Load().DBIsolation; got != (DBIsolation{}) {
		t.Errorf("isolation = %+v, want nothing configured", got)
	}
}

func TestLoad_DBIsolationReadsItsVariables(t *testing.T) {
	t.Setenv("CORS_ORIGINS", "https://app.test")
	t.Setenv("EXCALIBASE_DB_ISOLATION_POOL", " "+isolationPool+" ")
	t.Setenv("EXCALIBASE_DB_ISOLATION_ADDRESS", isolationIPv4)
	t.Setenv("EXCALIBASE_DB_ISOLATION_DEFAULT_POOL", defaultPool)
	t.Setenv("EXCALIBASE_DB_ISOLATION_DNS_TOKEN", "token-value")
	t.Setenv("EXCALIBASE_DB_ISOLATION_DNS_ZONE_ID", isolationZoneID)
	want := DBIsolation{Pool: isolationPool, Address: isolationIPv4, DefaultPool: defaultPool, DNSToken: "token-value", DNSZoneID: isolationZoneID}
	if got := Load().DBIsolation; got != want {
		t.Errorf("isolation = %+v", got)
	}
}

func TestDBIsolation_ReadyNeedsThePoolAndTheDNSToken(t *testing.T) {
	full := DBIsolation{Pool: isolationPool, Address: isolationIPv4, DefaultPool: defaultPool, DNSToken: "t", DNSZoneID: isolationZoneID}
	if !full.PoolConfigured() || !full.DNSConfigured() {
		t.Fatalf("%+v must be configured", full)
	}
	if (DBIsolation{DNSToken: "t", DNSZoneID: isolationZoneID}).PoolConfigured() {
		t.Error("no pool reads as configured")
	}
	if (DBIsolation{Pool: isolationPool, Address: isolationIPv4}).DNSConfigured() {
		t.Error("no token reads as configured")
	}
}

func TestValidate_DBIsolationRefusesHalfASetting(t *testing.T) {
	bad := []DBIsolation{
		{Pool: isolationPool},
		{Address: isolationIPv4},
		{DefaultPool: defaultPool},
		{Pool: isolationPool, Address: isolationIPv4},
		{Pool: isolationPool, Address: isolationIPv4, DefaultPool: isolationPool},
		{Pool: isolationPool, Address: isolationIPv4, DefaultPool: "Not A Pool"},
		{Pool: isolationPool, Address: "2001:db8::20", DefaultPool: defaultPool},
		{Pool: isolationPool, Address: "0.0.0.0", DefaultPool: defaultPool},
		{Pool: isolationPool, Address: "203.0.113.0/24", DefaultPool: defaultPool},
		{Pool: "Not A Pool", Address: isolationIPv4, DefaultPool: defaultPool},
		{DNSToken: "t"},
		{DNSZoneID: isolationZoneID},
		{DNSToken: "t", DNSZoneID: "example.com"},
	}
	for _, setting := range bad {
		if err := setting.validate(); err == nil {
			t.Errorf("%+v accepted", setting)
		}
	}
	good := []DBIsolation{{}, {Pool: isolationPool, Address: isolationIPv4, DefaultPool: defaultPool}, {Pool: isolationPool, Address: isolationIPv4, DefaultPool: defaultPool, DNSToken: "t", DNSZoneID: isolationZoneID}}
	for _, setting := range good {
		if err := setting.validate(); err != nil {
			t.Errorf("%+v refused: %v", setting, err)
		}
	}
}

func TestValidate_HalfAnIsolationSettingRefusesBoot(t *testing.T) {
	t.Setenv("CORS_ORIGINS", "https://app.test")
	cfg := Load()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("the loaded defaults must validate: %v", err)
	}
	cfg.DBIsolation = DBIsolation{Pool: isolationPool}
	if err := cfg.Validate(); err == nil {
		t.Error("boot accepted a pool without its address")
	}
}
