package main

import (
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/pkg/vault"
)

// countingSecrets records every vault call.
type countingSecrets struct {
	mu    sync.Mutex
	calls int
	inner *vault.Vault
}

func (c *countingSecrets) Get(path string) (map[string]string, error) {
	c.mu.Lock()
	c.calls++
	c.mu.Unlock()
	return c.inner.Get(path)
}

func (c *countingSecrets) PutIfAbsent(path string, data map[string]string) (bool, error) {
	c.mu.Lock()
	c.calls++
	c.mu.Unlock()
	return c.inner.PutIfAbsent(path, data)
}

func hostKeyTestVault(t *testing.T) *vault.Vault {
	t.Helper()
	v, err := vault.NewWithStore(vault.NewMemoryStore())
	if err != nil {
		t.Fatal(err)
	}
	res, err := v.Init(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.Unseal(res.Shares[0]); err != nil {
		t.Fatal(err)
	}
	return v
}

// EXC-966: with the feature on, the control plane stores the bastion's host
// key at boot; off, or on a single host, it never touches the vault for it.
func TestSSHBastionHostKey_IsStoredOnlyWithTheFeatureOn(t *testing.T) {
	for name, cfg := range map[string]config.AppConfig{
		"off":         {ProvisionerMode: "k8s"},
		"single host": {ProvisionerMode: "docker", DarkFeatures: []features.Feature{features.SSHBastion}},
	} {
		secrets := &countingSecrets{inner: hostKeyTestVault(t)}
		startSSHBastionHostKey(cfg, secrets)()
		if secrets.calls != 0 {
			t.Errorf("%s: the vault was called %d times", name, secrets.calls)
		}
	}
	v := hostKeyTestVault(t)
	stop := startSSHBastionHostKey(config.AppConfig{ProvisionerMode: "k8s", DarkFeatures: []features.Feature{features.SSHBastion}}, v)
	defer stop()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := v.Get(domain.SSHBastionHostKeyPath); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no host key was stored with the feature on")
}

// Without a vault there is nothing to store into, and nothing starts.
func TestSSHBastionHostKey_NoVaultStartsNothing(t *testing.T) {
	startSSHBastionHostKey(config.AppConfig{ProvisionerMode: "k8s", DarkFeatures: []features.Feature{features.SSHBastion}}, nil)()
}
