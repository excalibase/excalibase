package vault

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

// EnsureReady makes a selfhosted vault usable with no operator steps:
//
//   - Fresh vault (not initialized): Init(1,1) — which auto-unseals — and, when
//     the operator is not holding the key themselves (envKey == ""), persist the
//     generated key to keyFilePath (0600) so a restart can auto-unseal.
//   - Restart (initialized but sealed): unseal from envKey (operator-held,
//     e.g. a Cloudflare secret) if set, otherwise from the persisted keyFilePath.
//   - Already unsealed: no-op.
//
// This is the docker/selfhosted equivalent of the k8s bootstrap Job's vault
// init+unseal step. Cloud/k8s deployments keep using that Job and do not call
// this. The persisted key lives on the STORAGE_PATH disk while the vault data
// lives in the platform Postgres — fine for single-tenant selfhosted; operators
// wanting separation set VAULT_UNSEAL_KEY and remove the file.
func EnsureReady(v *Vault, keyFilePath, envKey string) error {
	lostRace := false
	if !v.Initialized() {
		res, err := v.Init(1, 1)
		if err == nil {
			if envKey == "" {
				if err := writeKeyFile(keyFilePath, res.Shares[0]); err != nil {
					return fmt.Errorf("persist unseal key: %w", err)
				}
			}
			return nil // Init auto-unseals.
		}
		if !errors.Is(err, ErrAlreadyInit) {
			return fmt.Errorf("vault auto-init: %w", err)
		}
		// Another replica initialised it first; open it with the key it files.
		lostRace = true
	}

	if !v.Sealed() {
		return nil
	}

	wait := time.Duration(0)
	if lostRace {
		wait = keyFileWait
	}
	key, err := unsealKey(keyFilePath, envKey, wait)
	if err != nil {
		return err
	}
	if _, err := v.Unseal(key); err != nil {
		return fmt.Errorf("vault auto-unseal: %w", err)
	}
	return nil
}

// keyFileWait is how long a replica that lost the init race waits for the
// winner to file the unseal key, which it does just after initialising.
var keyFileWait = 10 * time.Second

func unsealKey(keyFilePath, envKey string, wait time.Duration) (string, error) {
	if key := strings.TrimSpace(envKey); key != "" {
		return key, nil
	}
	deadline := time.Now().Add(wait)
	for {
		b, err := os.ReadFile(keyFilePath)
		if err == nil && strings.TrimSpace(string(b)) != "" {
			return strings.TrimSpace(string(b)), nil
		}
		if time.Now().After(deadline) {
			if err == nil {
				err = errors.New("the file is empty")
			}
			return "", fmt.Errorf("vault is sealed and no unseal key available (set VAULT_UNSEAL_KEY or restore %s): %w", keyFilePath, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// writeKeyFile files the key with 0600 through a rename, so a replica reading
// it while it is written sees all of it or nothing.
func writeKeyFile(path, key string) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(key), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
