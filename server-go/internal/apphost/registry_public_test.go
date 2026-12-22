package apphost_test

import (
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

func TestCheckPublicRegistryHost_RefusesPrivateAddresses(t *testing.T) {
	for _, host := range []string{
		"10.0.0.5", "10.0.0.5:5000", "127.0.0.1", "169.254.169.254", "[::1]", "[::1]:5000",
		"100.64.0.1", "192.168.1.9:443", "localhost", "localhost:5000", "registry.local",
		"x.svc", "reg.internal:5000", "registry", "reg.svc.cluster.local",
	} {
		err := apphost.CheckPublicRegistryHost(host, nil)
		if !errors.Is(err, apphost.ErrPrivateRegistry) {
			t.Errorf("%q: want ErrPrivateRegistry, got %v", host, err)
		}
	}
}

func TestCheckPublicRegistryHost_AcceptsPublicNames(t *testing.T) {
	for _, host := range []string{"ghcr.io", "docker.io", "registry.example.com:5000", "8.8.8.8", "my.registry.example:5000"} {
		if err := apphost.CheckPublicRegistryHost(host, nil); err != nil {
			t.Errorf("%q must be accepted: %v", host, err)
		}
	}
}

func TestCheckPublicRegistryHost_OperatorListedHostPasses(t *testing.T) {
	allowed := []string{"localhost:5000", "10.0.0.5:5000"}
	for _, host := range allowed {
		if err := apphost.CheckPublicRegistryHost(host, allowed); err != nil {
			t.Errorf("%q is the operator's own registry: %v", host, err)
		}
	}
	if err := apphost.CheckPublicRegistryHost("localhost:6000", allowed); !errors.Is(err, apphost.ErrPrivateRegistry) {
		t.Errorf("only the listed host and port pass, got %v", err)
	}
}

func TestErrPrivateRegistry_NamesNoInternals(t *testing.T) {
	want := "that registry address is private; use a registry that is reachable from the internet"
	if got := apphost.ErrPrivateRegistry.Error(); got != want {
		t.Fatalf("got %q", got)
	}
}
