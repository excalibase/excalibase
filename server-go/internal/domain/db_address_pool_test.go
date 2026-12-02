package domain

import "testing"

func TestDBAddressPoolKnowsOnlyTheDefaultAndTheQuarantine(t *testing.T) {
	for _, pool := range []DBAddressPool{DBAddressPoolDefault, DBAddressPoolQuarantine} {
		if !pool.Valid() {
			t.Errorf("%q must be valid", pool)
		}
	}
	for _, pool := range []DBAddressPool{"", "Default", "db-a", "quarantine "} {
		if pool.Valid() {
			t.Errorf("%q must be refused", pool)
		}
	}
}

func TestDBAddressPoolWireNames(t *testing.T) {
	if DBAddressPoolDefault != "default" || DBAddressPoolQuarantine != "quarantine" {
		t.Fatal("the stored names are the migration's CHECK values and must not change")
	}
}
