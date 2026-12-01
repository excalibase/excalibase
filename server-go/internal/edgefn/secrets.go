package edgefn

import (
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"

	"github.com/excalibase/provisioning-poc/internal/vaultclient"
	"github.com/excalibase/provisioning-poc/pkg/vault"
)

// ErrSecretsUnavailable marks a vault read or write that failed, as opposed to
// a request the store refused: callers answer it as a service problem, not as
// a bad request, and never show its cause to a customer.
var ErrSecretsUnavailable = errors.New("function secrets are unavailable")

// MaxSecretCount caps secrets per project. Keeps bundle size bounded and
// discourages misuse as general-purpose key-value storage.
const MaxSecretCount = 100

// MaxSecretValueLen caps the length of a single secret value.
const MaxSecretValueLen = 4096

// secretKeyPattern — env var naming: letters, digits, underscore, no leading digit.
var secretKeyPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

// reservedSecretKeys are injected automatically by the runtime and cannot be overridden.
var reservedSecretKeys = map[string]bool{
	"EXCALIBASE_URL":           true,
	"EXCALIBASE_FUNCTIONS_URL": true,
	"EXCALIBASE_PROJECT_ID":    true,
	"EXCALIBASE_DB_URL":        true,
}

// ValidateSecretKey returns nil if the key is a valid env var identifier
// and not reserved by the platform.
func ValidateSecretKey(key string) error {
	if err := validateSecretKeyShape(key); err != nil {
		return err
	}
	if reservedSecretKeys[key] {
		return fmt.Errorf("secret key %q is reserved and cannot be set", key)
	}
	return nil
}

func validateSecretKeyShape(key string) error {
	if !secretKeyPattern.MatchString(key) {
		return fmt.Errorf("invalid secret key: must match [A-Za-z_][A-Za-z0-9_]{0,63}")
	}
	return nil
}

// SecretsStore persists per-project function secrets in the vault.
// Vault path: projects/{projectId}/edgefn/secrets — project-scoped only,
// no org dimension (projectId is globally unique).
// Stored as a single map[string]string entry — all secrets for a project
// are loaded and reloaded together. Keeps the worker deploy step simple.
//
// Set and Delete read the whole map and write it back, so every change to a
// project's secrets runs under LockProjectSecrets: two at once would both
// start from the same map and the second write would undo the first (EXC-897).
type SecretsStore struct {
	vault vaultclient.VaultClient
}

// projectSecretLocks holds one lock per project in this process, so callers on
// one replica queue here before they touch the shared lock below.
var projectSecretLocks sync.Map // projectID -> *sync.Mutex

// secretsLockSource is the platform database's lock pool, set once at boot. A
// replica set shares one vault, so the in-process lock alone would let two
// replicas read the same map and the second write undo the first (EXC-914).
var secretsLockSource atomic.Pointer[lockSource]

type lockSource struct {
	lock func(key int64) storage.LeaderLock
}

const (
	secretsLockPrefix = "function-secrets:"
	secretsLockPoll   = 50 * time.Millisecond
)

// secretsLockWait bounds how long a change waits for another one to finish.
var secretsLockWait = 30 * time.Second

// ErrSecretsBusy is a change to a project's secrets that could not start
// because another one, here or on another replica, kept running.
var ErrSecretsBusy = errors.New("another change to this project's function secrets is running; retry in a moment")

// ShareSecretsLock makes LockProjectSecrets hold across replicas: lock is the
// platform database's lifecycle lock pool. Without it the lock holds in this
// process only, which is right for one replica and for tests.
func ShareSecretsLock(lock func(key int64) storage.LeaderLock) {
	if lock == nil {
		secretsLockSource.Store(nil)
		return
	}
	secretsLockSource.Store(&lockSource{lock: lock})
}

// LockProjectSecrets takes the project's secrets lock, on every replica, and
// returns the unlock. It fails with ErrSecretsBusy when the lock is not free
// within secretsLockWait, and with the lock's own error when it cannot be asked.
func LockProjectSecrets(ctx context.Context, projectID string) (func(), error) {
	held, _ := projectSecretLocks.LoadOrStore(projectID, &sync.Mutex{})
	mutex := held.(*sync.Mutex)
	mutex.Lock()
	shared := secretsLockSource.Load()
	if shared == nil {
		return mutex.Unlock, nil
	}
	waitCtx, cancel := context.WithTimeout(ctx, secretsLockWait)
	defer cancel()
	lease, err := storage.AcquireWait(waitCtx, shared.lock(storage.LockKey(secretsLockPrefix, projectID)), secretsLockPoll)
	if err != nil {
		mutex.Unlock()
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return nil, ErrSecretsBusy
		}
		return nil, fmt.Errorf("%w: lock: %w", ErrSecretsUnavailable, err)
	}
	return func() {
		defer mutex.Unlock()
		if err := lease.Release(context.WithoutCancel(ctx)); err != nil {
			log.Printf("ERROR: function secrets lock for %s: %v", projectID, err)
		}
	}, nil
}

// FunctionSecretsProject names the project whose function secrets a vault path
// holds, and reports whether the path is exactly that.
func FunctionSecretsProject(path string) (string, bool) {
	rest, found := strings.CutPrefix(path, "projects/")
	projectID, tail, cut := strings.Cut(rest, "/")
	if !found || !cut || projectID == "" || tail != "edgefn/secrets" {
		return "", false
	}
	return projectID, true
}

func NewSecretsStore(vault vaultclient.VaultClient) *SecretsStore {
	return &SecretsStore{vault: vault}
}

func (s *SecretsStore) vaultPath(projectID string) string {
	return fmt.Sprintf("projects/%s/edgefn/secrets", projectID)
}

// GetAll returns every secret for the project as a map. A project that has
// none yet returns an empty map — the normal state for new projects. Any other
// vault failure is an error: reading it as "no secrets" would deploy a function
// without them, and let Set overwrite the project's other secrets (EXC-447).
func (s *SecretsStore) GetAll(projectID string) (map[string]string, error) {
	if s.vault == nil {
		return map[string]string{}, nil
	}
	data, err := s.vault.Get(s.vaultPath(projectID))
	if errors.Is(err, vault.ErrNotFound) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%w: read: %w", ErrSecretsUnavailable, err)
	}
	if data == nil {
		return map[string]string{}, nil
	}
	return data, nil
}

// ListKeys returns only the keys (not values) in deterministic order.
func (s *SecretsStore) ListKeys(projectID string) ([]string, error) {
	all, err := s.GetAll(projectID)
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(all))
	for k := range all {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys, nil
}

// Set stores (or updates) a single secret. Reads the full map, updates one key
// and writes it back, all under the project's lock.
func (s *SecretsStore) Set(projectID, key, value string) error {
	if s.vault == nil {
		return fmt.Errorf("vault not configured")
	}
	if err := ValidateSecretKey(key); err != nil {
		return err
	}
	if len(value) == 0 {
		return fmt.Errorf("secret value must not be empty")
	}
	if len(value) > MaxSecretValueLen {
		return fmt.Errorf("secret value exceeds max length %d", MaxSecretValueLen)
	}
	unlock, err := LockProjectSecrets(context.Background(), projectID)
	if err != nil {
		return err
	}
	defer unlock()
	all, err := s.GetAll(projectID)
	if err != nil {
		return err
	}
	if _, exists := all[key]; !exists && len(all) >= MaxSecretCount {
		return fmt.Errorf("project has reached the max of %d secrets", MaxSecretCount)
	}
	all[key] = value
	return s.put(projectID, all)
}

// Delete removes a single key from the project's secret map. Missing key is not
// an error (idempotent). A key that is now reserved can still be deleted, so a
// secret saved before the name was reserved can be cleaned up.
func (s *SecretsStore) Delete(projectID, key string) error {
	if s.vault == nil {
		return fmt.Errorf("vault not configured")
	}
	if err := validateSecretKeyShape(key); err != nil {
		return err
	}
	unlock, err := LockProjectSecrets(context.Background(), projectID)
	if err != nil {
		return err
	}
	defer unlock()
	all, err := s.GetAll(projectID)
	if err != nil {
		return err
	}
	if _, ok := all[key]; !ok {
		return nil
	}
	delete(all, key)
	return s.put(projectID, all)
}

func (s *SecretsStore) put(projectID string, all map[string]string) error {
	if err := s.vault.Put(s.vaultPath(projectID), all); err != nil {
		return fmt.Errorf("%w: write: %w", ErrSecretsUnavailable, err)
	}
	return nil
}

// BuildEnvForDeploy merges user secrets with the platform's built-in env vars.
// Built-ins always win over user values — platform identity is not overridable.
func (s *SecretsStore) BuildEnvForDeploy(projectID string, builtins map[string]string) (map[string]string, error) {
	user, err := s.GetAll(projectID)
	if err != nil {
		return nil, err
	}
	merged := make(map[string]string, len(user)+len(builtins))
	for k, v := range user {
		merged[k] = v
	}
	for k, v := range builtins {
		merged[k] = v
	}
	return merged, nil
}
