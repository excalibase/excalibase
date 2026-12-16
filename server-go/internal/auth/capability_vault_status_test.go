package auth

import "testing"

func TestVaultStatusCapabilityParsesAndIsNeverDelegated(t *testing.T) {
	parsed, err := ParseCapability("vault:status")
	if err != nil || parsed != VaultStatusCapability() {
		t.Fatalf("vault:status parsed as %v, %v", parsed, err)
	}
	if Delegable(VaultStatusCapability()) {
		t.Error("a token must not pass vault:status on to a token it mints")
	}
}
