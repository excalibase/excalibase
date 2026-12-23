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

// splitVault is a sealed vault that needs three of five shares, with keyFile holding the given one.
func splitVault(t *testing.T, keyFile func(shares []string) string) (*vault.Vault, config.AppConfig, []string) {
	t.Helper()
	store := vault.NewMemoryStore()
	first, err := vault.NewWithStore(store)
	if err != nil {
		t.Fatal(err)
	}
	res, err := first.Init(5, 3)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "unseal.key"), []byte(keyFile(res.Shares)), 0o600); err != nil {
		t.Fatal(err)
	}
	sealed, err := vault.NewWithStore(store)
	if err != nil {
		t.Fatal(err)
	}
	return sealed, config.AppConfig{ProvisionerMode: "docker", StoragePath: dir}, res.Shares
}

// One share of several opens nothing: the command must not go on against a sealed vault (EXC-1188).
func TestCLIVaultNeedingSeveralSharesAsksForThemAll(t *testing.T) {
	for name, keyFile := range map[string]func([]string) string{
		"the key file holds one share": func(shares []string) string { return shares[4] },
		"the key file is stale":        func([]string) string { return strings.Repeat("ab", 33) },
	} {
		v, cfg, shares := splitVault(t, keyFile)
		asked := 0
		err := unlockCLIVault(v, cfg, func(string) (string, error) {
			if asked >= 3 {
				return "", errors.New("asked too often")
			}
			asked++
			return shares[asked-1], nil
		})
		if err != nil || v.Sealed() || asked != 3 {
			t.Errorf("%s: err=%v sealed=%t asked=%d, want all three shares asked and an open vault", name, err, v.Sealed(), asked)
		}
	}
}

func TestCLIVaultOpensWithTheKeyFromTheEnvironment(t *testing.T) {
	v, cfg, keyPath := installedVault(t)
	t.Setenv("VAULT_UNSEAL_KEY", readKeyFile(t, keyPath))
	removeKeyFile(t, keyPath)
	if err := unlockCLIVaultAsConfigured(v, cfg, refusePrompt(t)); err != nil || v.Sealed() {
		t.Fatalf("err=%v sealed=%t", err, v.Sealed())
	}
}

// The command reads the unseal settings the server reads: a manual install is asked even with a key file left over.
func TestCLIVaultFollowsTheConfiguredUnsealProvider(t *testing.T) {
	v, cfg, _ := installedVault(t)
	t.Setenv("VAULT_UNSEAL_PROVIDER", config.UnsealProviderManual)
	asked := 0
	err := unlockCLIVaultAsConfigured(v, cfg, func(string) (string, error) {
		asked++
		return "", errors.New("cancelled")
	})
	if err == nil || asked != 1 || !v.Sealed() {
		t.Fatalf("err=%v asked=%d sealed=%t, want a prompt and a sealed vault", err, asked, v.Sealed())
	}
}

// reset-password, recover-instances and trust-backfill open the platform store by one path, so none of them
// can go on with a sealed vault.
func TestEveryCommandOpensTheStoreThroughTheUnlock(t *testing.T) {
	for file, commands := range map[string]int{"cli.go": 2, "trust_backfill_cli.go": 1} {
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Count(string(source), "sqlStore := openPlatformStoreCLI("); got != commands {
			t.Errorf("%s opens the store %d times, want %d", file, got, commands)
		}
		// openPlatformStoreCLI reads the unseal settings the server reads; unlockCLIVault alone has none.
		if file == "cli.go" && !strings.Contains(string(source), "unlockCLIVaultAsConfigured(v, cfg, readSecretFromTerminal(os.Stdin))") {
			t.Error("openPlatformStoreCLI opens the vault without the configured unseal settings")
		}
		if file != "cli.go" && strings.Contains(string(source), "pgstore.New(") {
			t.Errorf("%s opens the database around the unlock", file)
		}
	}
}
