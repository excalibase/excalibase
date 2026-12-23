package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/pkg/vault"
)

// installedVault is a vault a server already initialized, opened again as a CLI command opens it: sealed.
func installedVault(t *testing.T) (*vault.Vault, config.AppConfig, string) {
	t.Helper()
	store := vault.NewMemoryStore()
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "unseal.key")
	if _, err := newLocalVault(store, true, keyPath, ""); err != nil {
		t.Fatal(err)
	}
	sealed, err := vault.NewWithStore(store)
	if err != nil {
		t.Fatal(err)
	}
	return sealed, config.AppConfig{ProvisionerMode: "docker", StoragePath: dir}, keyPath
}

func readKeyFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(raw))
}

func removeKeyFile(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}

func refusePrompt(t *testing.T) func(string) (string, error) {
	return func(prompt string) (string, error) {
		t.Errorf("asked %q", prompt)
		return "", errors.New("no one to answer")
	}
}

// EXC-1188: a default install unseals itself and its operator was never given a share.
func TestCLIVaultOfADefaultInstallOpensWithTheServersKey(t *testing.T) {
	v, cfg, _ := installedVault(t)
	if err := unlockCLIVault(v, cfg, refusePrompt(t)); err != nil {
		t.Fatal(err)
	}
	if v.Sealed() {
		t.Fatal("the vault is still sealed")
	}
}

// Manual unseal and a cluster install keep asking: the command must not open them by itself.
func TestCLIVaultStillAsksWhereTheOperatorHoldsTheKey(t *testing.T) {
	for name, change := range map[string]func(*config.AppConfig){
		"manual unseal":   func(c *config.AppConfig) { c.VaultUnseal.Provider = config.UnsealProviderManual },
		"cluster install": func(c *config.AppConfig) { c.ProvisionerMode = "k8s" },
	} {
		v, cfg, _ := installedVault(t)
		change(&cfg)
		asked := 0
		err := unlockCLIVault(v, cfg, func(string) (string, error) {
			asked++
			return "", errors.New("cancelled")
		})
		if err == nil || asked != 1 || !v.Sealed() {
			t.Errorf("%s: err=%v asked=%d sealed=%t, want a prompt and a sealed vault", name, err, asked, v.Sealed())
		}
	}
}

func TestCLIVaultAsksWhenTheKeyFileIsGone(t *testing.T) {
	v, cfg, keyPath := installedVault(t)
	key := readKeyFile(t, keyPath)
	removeKeyFile(t, keyPath)
	err := unlockCLIVault(v, cfg, func(string) (string, error) { return key, nil })
	if err != nil || v.Sealed() {
		t.Fatalf("err=%v sealed=%t", err, v.Sealed())
	}
}

func TestCLIVaultThatWasNeverInitializedIsRefused(t *testing.T) {
	v, err := vault.NewWithStore(vault.NewMemoryStore())
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.AppConfig{ProvisionerMode: "docker", StoragePath: t.TempDir()}
	if err := unlockCLIVault(v, cfg, refusePrompt(t)); err == nil || v.Initialized() {
		t.Fatalf("err=%v initialized=%t: a command must never initialize a vault", err, v.Initialized())
	}
}
