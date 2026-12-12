package auth

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func TestReservedForSSHBastion(t *testing.T) {
	cases := map[string]bool{
		"sshbastion:authorize":                   true,
		"sshbastion:keys:read":                   true,
		"vault:read:ssh-bastion/host-key":        true,
		"vault:read:ssh-bastion/other":           true,
		"vault:list:ssh-bastion":                 true,
		"service-tokens:manage:svc-ssh-bastion":  true,
		"vault:read:ssh-bastionx/host-key":       false,
		"vault:read:pki/signing/*":               false,
		"service-tokens:manage:svc-ssh-bastionx": false,
		"service-tokens:manage:svc-graphql":      false,
		"projects:info:read":                     false,
		"policies:read":                          false,
	}
	for raw, want := range cases {
		parsed, err := ParseCapability(raw)
		if err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		if got := ReservedForSSHBastion(parsed); got != want {
			t.Errorf("%s = %v, want %v", raw, got, want)
		}
	}
	if !AnyReservedForSSHBastion([]string{"policies:read", "not a capability", "sshbastion:report"}) {
		t.Error("a list with one bastion grant was not reserved")
	}
	if AnyReservedForSSHBastion([]string{"policies:read", "not a capability"}) {
		t.Error("a list without one was reserved")
	}
}

func TestIsSSHBastionPrincipal(t *testing.T) {
	cases := map[string]struct {
		user *domain.User
		want bool
	}{
		"the bastion":         {&domain.User{Username: domain.SSHBastionPrincipal, Kind: domain.UserKindService}, true},
		"a human of the name": {&domain.User{Username: domain.SSHBastionPrincipal, Kind: domain.UserKindHuman}, false},
		"another service":     {&domain.User{Username: "svc-graphql", Kind: domain.UserKindService}, false},
		"nobody":              {nil, false},
	}
	for name, tc := range cases {
		if got := IsSSHBastionPrincipal(tc.user); got != tc.want {
			t.Errorf("%s = %v", name, got)
		}
	}
}
