package vault

// VaultStore abstracts the storage backend for the vault. Postgres backs
// every deployment mode; MemoryStore exists for tests.
type VaultStore interface {
	// GetBarrier reads the encrypted barrier key and metadata.
	// Returns nil, nil, nil if not initialized.
	GetBarrier() (encryptedBarrier []byte, meta []byte, err error)

	// PutBarrierIfAbsent stores the barrier only when none exists, atomically,
	// and reports whether it wrote. It is how two replicas racing to initialise
	// a fresh database end with exactly one winner.
	PutBarrierIfAbsent(encryptedBarrier, meta []byte) (bool, error)

	// ReplaceBarrier swaps the barrier for a new one only while the stored
	// barrier is still old, atomically, and reports whether it did. A replica
	// that lost a race to another rekey gets false instead of overwriting it.
	ReplaceBarrier(old, encryptedBarrier, meta []byte) (bool, error)

	// GetSecret reads a secret entry by path.
	// Returns nil, nil if not found.
	GetSecret(path string) ([]byte, error)

	// PutSecret stores a secret entry (already encrypted) at path.
	PutSecret(path string, data []byte) error

	// PutSecretIfAbsent stores data only when path holds nothing, atomically;
	// it reports whether it wrote.
	PutSecretIfAbsent(path string, data []byte) (bool, error)

	// ReplaceSecretIf overwrites path with data only while it still holds old,
	// atomically, and reports whether it wrote.
	ReplaceSecretIf(path string, old, data []byte) (bool, error)

	// DeleteSecret removes a secret by path.
	DeleteSecret(path string) error

	// DeletePrefix removes every secret whose path starts with the given
	// prefix and returns the number deleted. Empty prefix is rejected.
	// Implementations should perform this in a single transaction so
	// callers see all-or-nothing semantics.
	DeletePrefix(prefix string) (int, error)

	// ListSecrets returns all secret paths matching the given prefix.
	// Pass empty string to list all secrets.
	ListSecrets(prefix string) ([]string, error)

	// Close releases any resources.
	Close() error
}
