package main

import (
	"testing"

	"github.com/excalibase/provisioning-poc/pkg/vault"
)

// What Studio is told comes from the two settings and the vault, never a default.
func TestSSHAccessSourceTakesTheConfiguredAddress(t *testing.T) {
	t.Setenv("SSH_BASTION_PUBLIC_HOST", "203.0.113.10")
	t.Setenv("SSH_BASTION_PUBLIC_PORT", "2222")
	secrets, err := vault.NewWithStore(vault.NewMemoryStore())
	if err != nil {
		t.Fatal(err)
	}
	source := sshAccessSource(secrets, nil)
	if source.Host != "203.0.113.10" || source.Port != 2222 || source.HostKey == nil {
		t.Fatalf("source = %+v", source)
	}
	if _, err := source.HostKey(); err == nil {
		t.Fatal("an uninitialised vault gave a host key")
	}
	t.Setenv("SSH_BASTION_PUBLIC_PORT", "")
	if unset := sshAccessSource(nil, nil); unset.Host != "" || unset.Port != 0 || unset.HostKey != nil {
		t.Fatalf("half a setting and no vault gave %+v", unset)
	}
}
