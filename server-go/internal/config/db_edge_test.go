package config

import (
	"reflect"
	"testing"
)

func TestLoad_DBEdgeAddressesAreTheListedIPs(t *testing.T) {
	t.Setenv("CORS_ORIGINS", "https://app.test")
	t.Setenv("DB_EDGE_ADDRESSES", " 203.0.113.10, ,2001:db8::10 ")
	want := []string{"203.0.113.10", "2001:db8::10"}
	if got := Load().DBEdgeAddresses; !reflect.DeepEqual(got, want) {
		t.Errorf("addresses: %v", got)
	}
}

func TestLoad_NoDBEdgeAddressesByDefault(t *testing.T) {
	t.Setenv("CORS_ORIGINS", "https://app.test")
	t.Setenv("DB_EDGE_ADDRESSES", "")
	if got := Load().DBEdgeAddresses; len(got) != 0 {
		t.Errorf("addresses: %v", got)
	}
}

func TestValidate_ADBEdgeAddressMustBeOneIP(t *testing.T) {
	for _, entry := range []string{"203.0.113.0/24", "db.example.com", "203.0.113.10:5432", "999.1.1.1", "0.0.0.0", "::"} {
		if err := validateDBEdgeAddresses([]string{entry}); err == nil {
			t.Errorf("%q accepted", entry)
		}
	}
	if err := validateDBEdgeAddresses([]string{"203.0.113.10", "2001:db8::10"}); err != nil {
		t.Errorf("valid list refused: %v", err)
	}
}

func TestValidate_AnInvalidDBEdgeAddressRefusesBoot(t *testing.T) {
	if err := (AppConfig{DBEdgeAddresses: []string{"nope"}}).Validate(); err == nil {
		t.Error("boot accepted an invalid DB_EDGE_ADDRESSES")
	}
}
