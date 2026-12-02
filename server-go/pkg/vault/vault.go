package vault

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"sync"

	"github.com/excalibase/provisioning-poc/pkg/vault/shamir"
)

var (
	ErrSealed         = errors.New("vault is sealed")
	ErrNotInitialized = errors.New("vault is not initialized")
	ErrAlreadyInit    = errors.New("vault is already initialized")
	ErrNotFound       = errors.New("secret not found")
	// ErrBarrierChanged: another replica rekeyed first. Nothing was written;
	// read the vault's state again and retry if the rekey is still wanted.
	ErrBarrierChanged = errors.New("another replica changed the unseal keys first")
)

type Vault struct {
	store      VaultStore
	barrierKey []byte // decrypted barrier key, nil when sealed
	mu         sync.RWMutex

	// unseal progress
	unsealShares [][]byte
	threshold    int
}

type InitResult struct {
	Shares    []string // hex-encoded key shares
	Threshold int
}

type UnsealProgress struct {
	Done      bool
	Progress  int
	Threshold int
}

// Status mirrors HashiCorp Vault's /sys/seal-status shape so the studio UI
// can drive the same init → unseal → ready routing flow. Threshold/Shares
// are zero before init; Progress is non-zero only mid-unseal.
type Status struct {
	Initialized bool
	Sealed      bool
	Threshold   int
	Shares      int
	Progress    int
	Type        string
}

type barrierMeta struct {
	EncryptedBarrier []byte `json:"encrypted_barrier"`
	Threshold        int    `json:"threshold"`
	Shares           int    `json:"shares"`
}

// NewWithStore creates a vault on the given VaultStore backend.
func NewWithStore(store VaultStore) (*Vault, error) {
	return newVault(store)
}

func newVault(store VaultStore) (*Vault, error) {
	v := &Vault{store: store}

	// Auto-unseal from env if initialized
	if v.Initialized() {
		if key := os.Getenv("VAULT_UNSEAL_KEY"); key != "" {
			v.autoUnseal(key)
		}
	}

	return v, nil
}

func (v *Vault) Close() error {
	return v.store.Close()
}

func (v *Vault) Initialized() bool {
	initialized, _ := v.CheckInitialized()
	return initialized
}

// CheckInitialized is Initialized that reports a store failure instead of
// reading it as "not initialized" — for callers that must not guess.
func (v *Vault) CheckInitialized() (bool, error) {
	barrier, _, err := v.store.GetBarrier()
	if err != nil {
		return false, err
	}
	return barrier != nil, nil
}

func (v *Vault) Sealed() bool {
	v.mu.RLock()
	defer v.mu.RUnlock()
	return v.barrierKey == nil
}

// Status returns a snapshot suitable for the studio's setup wizard. Reads
// barrier meta only when initialized so the pre-init path stays cheap.
func (v *Vault) Status() Status {
	s := Status{
		Initialized: v.Initialized(),
		Sealed:      v.Sealed(),
		Type:        "shamir",
	}
	if !s.Initialized {
		return s
	}
	if meta, err := v.getMeta(); err == nil {
		s.Threshold = meta.Threshold
		s.Shares = meta.Shares
	}
	v.mu.RLock()
	s.Progress = len(v.unsealShares)
	v.mu.RUnlock()
	return s
}

func (v *Vault) Init(shares, threshold int) (*InitResult, error) {
	return v.InitWrapped(shares, threshold, func(plain []string) ([]string, error) { return plain, nil })
}

// ShareWrapper protects freshly generated unseal shares before they leave the
// vault, e.g. by encrypting them under a KMS key. It must return one wrapped
// value per share.
type ShareWrapper func(shares []string) ([]string, error)

// InitWrapped initializes the vault and returns the shares as wrap produced
// them. The shares are wrapped before anything is persisted: if wrapping fails
// the vault stays uninitialized, because an initialized vault whose only share
// was lost could never be unsealed again.
func (v *Vault) InitWrapped(shares, threshold int, wrap ShareWrapper) (*InitResult, error) {
	if v.Initialized() {
		return nil, ErrAlreadyInit
	}
	if shares < 1 || threshold < 1 || threshold > shares {
		return nil, fmt.Errorf("invalid shares=%d threshold=%d", shares, threshold)
	}

	barrierKey, mek, encryptedBarrier, err := generateBarrierKeys()
	if err != nil {
		return nil, err
	}
	hexShares, err := splitMEKToHex(mek, shares, threshold)
	if err != nil {
		return nil, err
	}
	wrapped, err := wrap(hexShares)
	if err != nil {
		return nil, fmt.Errorf("wrap unseal shares: %w", err)
	}
	if len(wrapped) != len(hexShares) {
		return nil, fmt.Errorf("wrap unseal shares: got %d wrapped shares for %d", len(wrapped), len(hexShares))
	}

	created, err := v.storeBarrierMeta(encryptedBarrier, shares, threshold)
	if err != nil {
		return nil, err
	}
	if !created {
		return nil, ErrAlreadyInit
	}

	// Unseal immediately after init
	v.mu.Lock()
	v.barrierKey = barrierKey
	v.threshold = threshold
	v.mu.Unlock()

	if err := v.storePKIKeys(); err != nil {
		return nil, err
	}

	return &InitResult{
		Shares:    wrapped,
		Threshold: threshold,
	}, nil
}

// generateBarrierKeys creates the barrier key, MEK, and encrypted barrier.
func generateBarrierKeys() (barrierKey, mek, encryptedBarrier []byte, err error) {
	barrierKey, err = randomBytes(32)
	if err != nil {
		return nil, nil, nil, err
	}
	mek, err = randomBytes(32)
	if err != nil {
		return nil, nil, nil, err
	}
	encryptedBarrier, err = encrypt(mek, barrierKey)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("encrypt barrier: %w", err)
	}
	return barrierKey, mek, encryptedBarrier, nil
}

// storeBarrierMeta persists the encrypted barrier and its metadata, and
// reports false when another replica initialised the vault first.
func (v *Vault) storeBarrierMeta(encryptedBarrier []byte, shares, threshold int) (bool, error) {
	metaBytes, err := marshalMeta(encryptedBarrier, shares, threshold)
	if err != nil {
		return false, err
	}
	created, err := v.store.PutBarrierIfAbsent(encryptedBarrier, metaBytes)
	if err != nil {
		return false, fmt.Errorf("store barrier: %w", err)
	}
	return created, nil
}

func marshalMeta(encryptedBarrier []byte, shares, threshold int) ([]byte, error) {
	metaBytes, err := json.Marshal(barrierMeta{EncryptedBarrier: encryptedBarrier, Threshold: threshold, Shares: shares})
	if err != nil {
		return nil, fmt.Errorf("marshal barrier meta: %w", err)
	}
	return metaBytes, nil
}

// splitMEKToHex splits the MEK into Shamir shares and hex-encodes them.
func splitMEKToHex(mek []byte, shares, threshold int) ([]string, error) {
	var shareBytes [][]byte
	if shares == 1 && threshold == 1 {
		shareBytes = [][]byte{mek}
	} else {
		var err error
		shareBytes, err = shamir.Split(mek, shares, threshold)
		if err != nil {
			return nil, fmt.Errorf("shamir split: %w", err)
		}
	}
	hexShares := make([]string, len(shareBytes))
	for i, s := range shareBytes {
		hexShares[i] = hex.EncodeToString(s)
	}
	return hexShares, nil
}

// storePKIKeys generates and stores the EC-P256 signing keypair in the vault.
func (v *Vault) storePKIKeys() error {
	privPEM, pubPEM, err := generatePKI()
	if err != nil {
		return fmt.Errorf("generate PKI: %w", err)
	}
	if err := v.Put(legacyPrivatePath, legacyLeaf(privPEM)); err != nil {
		return fmt.Errorf("store pki private key: %w", err)
	}
	if err := v.Put(legacyPublicPath, legacyLeaf(pubPEM)); err != nil {
		return fmt.Errorf("store pki public key: %w", err)
	}
	return nil
}

func (v *Vault) Seal() {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.barrierKey = nil
	v.unsealShares = nil
}

func (v *Vault) Unseal(shareHex string) (*UnsealProgress, error) {
	if !v.Initialized() {
		return nil, ErrNotInitialized
	}
	if !v.Sealed() {
		return &UnsealProgress{Done: true, Progress: 0, Threshold: 0}, nil
	}

	shareBytes, err := hex.DecodeString(shareHex)
	if err != nil {
		return nil, fmt.Errorf("invalid share hex: %w", err)
	}

	encryptedBarrier, meta, err := v.readBarrier()
	if err != nil {
		return nil, err
	}

	v.mu.Lock()
	defer v.mu.Unlock()

	v.threshold = meta.Threshold
	v.unsealShares = append(v.unsealShares, shareBytes)

	if len(v.unsealShares) < meta.Threshold {
		return &UnsealProgress{
			Done:      false,
			Progress:  len(v.unsealShares),
			Threshold: meta.Threshold,
		}, nil
	}

	if err := v.applyUnsealShares(*meta, encryptedBarrier); err != nil {
		return nil, err
	}

	return &UnsealProgress{
		Done:      true,
		Progress:  meta.Threshold,
		Threshold: meta.Threshold,
	}, nil
}

// applyUnsealShares reconstructs the MEK from accumulated shares and decrypts
// the barrier key, which the caller read together with meta so that another
// replica's rekey cannot land between the two. Must be called with v.mu held. Clears unsealShares on any error.
func (v *Vault) applyUnsealShares(meta barrierMeta, encryptedBarrier []byte) error {
	mek, err := reconstructMEK(v.unsealShares, meta)
	if err != nil {
		v.unsealShares = nil
		return err
	}

	barrierKey, err := decrypt(mek, encryptedBarrier)
	if err != nil {
		v.unsealShares = nil
		return fmt.Errorf("decrypt barrier: %w (wrong shares?)", err)
	}

	v.barrierKey = barrierKey
	v.unsealShares = nil
	return nil
}

// reconstructMEK combines shares to recover the master encryption key.
// Single-share (1-of-1) setups bypass Shamir split/combine.
func reconstructMEK(shares [][]byte, meta barrierMeta) ([]byte, error) {
	if meta.Shares == 1 && meta.Threshold == 1 {
		return shares[0], nil
	}
	mek, err := shamir.Combine(shares)
	if err != nil {
		return nil, fmt.Errorf("shamir combine failed: %w", err)
	}
	return mek, nil
}

func (v *Vault) ResetUnseal() {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.unsealShares = nil
}

// Rekey replaces the unseal shares. The barrier key itself is unchanged, so a
// replica that is already unsealed keeps working; only a replica unsealing
// afterwards needs the new shares. The swap is made against the barrier read
// here: if another replica rekeyed meanwhile this returns ErrBarrierChanged
// rather than handing out shares the store no longer honours.
func (v *Vault) Rekey(shares, threshold int) (*InitResult, error) {
	if shares < 1 || threshold < 1 || threshold > shares {
		return nil, fmt.Errorf("invalid shares=%d threshold=%d", shares, threshold)
	}
	v.mu.RLock()
	if v.barrierKey == nil {
		v.mu.RUnlock()
		return nil, ErrSealed
	}
	currentBarrier := make([]byte, len(v.barrierKey))
	copy(currentBarrier, v.barrierKey)
	v.mu.RUnlock()

	oldBarrier, _, err := v.store.GetBarrier()
	if err != nil {
		return nil, fmt.Errorf("read barrier: %w", err)
	}
	newMEK, err := randomBytes(32)
	if err != nil {
		return nil, err
	}
	encryptedBarrier, err := encrypt(newMEK, currentBarrier)
	if err != nil {
		return nil, fmt.Errorf("encrypt barrier: %w", err)
	}
	hexShares, err := splitMEKToHex(newMEK, shares, threshold)
	if err != nil {
		return nil, err
	}
	metaBytes, err := marshalMeta(encryptedBarrier, shares, threshold)
	if err != nil {
		return nil, err
	}
	replaced, err := v.store.ReplaceBarrier(oldBarrier, encryptedBarrier, metaBytes)
	if err != nil {
		return nil, fmt.Errorf("store barrier: %w", err)
	}
	if !replaced {
		return nil, ErrBarrierChanged
	}
	return &InitResult{Shares: hexShares, Threshold: threshold}, nil
}

// --- Secret operations ---

func (v *Vault) Put(path string, data map[string]string) error {
	entry, err := v.sealEntry(data)
	if err != nil {
		return err
	}
	return v.store.PutSecret(path, entry)
}

// PutIfAbsent writes data only when nothing is stored at path, atomically in
// the store; created is false when a secret was already there (it is kept).
func (v *Vault) PutIfAbsent(path string, data map[string]string) (bool, error) {
	entry, err := v.sealEntry(data)
	if err != nil {
		return false, err
	}
	return v.store.PutSecretIfAbsent(path, entry)
}

// SecretVersion names one stored write of a secret; it changes on every write.
type SecretVersion string

// GetVersioned reads a secret together with the version a later PutIfVersion
// must present.
func (v *Vault) GetVersioned(path string) (map[string]string, SecretVersion, error) {
	entryBytes, err := v.readEntry(path)
	if err != nil {
		return nil, "", err
	}
	data, err := v.openEntry(entryBytes)
	if err != nil {
		return nil, "", err
	}
	return data, versionOf(entryBytes), nil
}

// PutIfVersion writes data only while the secret is still at version, so two
// writers that read the same state cannot both win; won is false for the
// loser, which must read again.
func (v *Vault) PutIfVersion(path string, version SecretVersion, data map[string]string) (won bool, err error) {
	current, err := v.store.GetSecret(path)
	if err != nil {
		return false, err
	}
	if current == nil || versionOf(current) != version {
		return false, nil
	}
	entry, err := v.sealEntry(data)
	if err != nil {
		return false, err
	}
	return v.store.ReplaceSecretIf(path, current, entry)
}

func versionOf(entry []byte) SecretVersion {
	sum := sha256.Sum256(entry)
	return SecretVersion(hex.EncodeToString(sum[:]))
}

// sealEntry encrypts data under a fresh DEK, itself encrypted with the barrier key.
func (v *Vault) sealEntry(data map[string]string) ([]byte, error) {
	v.mu.RLock()
	if v.barrierKey == nil {
		v.mu.RUnlock()
		return nil, ErrSealed
	}
	key := make([]byte, len(v.barrierKey))
	copy(key, v.barrierKey)
	v.mu.RUnlock()

	dek, err := randomBytes(32)
	if err != nil {
		return nil, err
	}
	plaintext, err := json.Marshal(data)
	if err != nil {
		return nil, fmt.Errorf("marshal secret data: %w", err)
	}
	encryptedData, err := encrypt(dek, plaintext)
	if err != nil {
		return nil, fmt.Errorf("encrypt data: %w", err)
	}
	encryptedDEK, err := encrypt(key, dek)
	if err != nil {
		return nil, fmt.Errorf("encrypt dek: %w", err)
	}
	entryBytes, err := json.Marshal(secretEntry{EncryptedData: encryptedData, EncryptedDEK: encryptedDEK})
	if err != nil {
		return nil, fmt.Errorf("marshal secret entry: %w", err)
	}
	return entryBytes, nil
}

func (v *Vault) Get(path string) (map[string]string, error) {
	entryBytes, err := v.readEntry(path)
	if err != nil {
		return nil, err
	}
	return v.openEntry(entryBytes)
}

// readEntry reads the stored bytes once; a sealed vault refuses before touching the store.
func (v *Vault) readEntry(path string) ([]byte, error) {
	v.mu.RLock()
	sealed := v.barrierKey == nil
	v.mu.RUnlock()
	if sealed {
		return nil, ErrSealed
	}
	entryBytes, err := v.store.GetSecret(path)
	if err != nil {
		return nil, err
	}
	if entryBytes == nil {
		return nil, ErrNotFound
	}
	return entryBytes, nil
}

// openEntry decrypts one stored entry with the barrier key.
func (v *Vault) openEntry(entryBytes []byte) (map[string]string, error) {
	v.mu.RLock()
	if v.barrierKey == nil {
		v.mu.RUnlock()
		return nil, ErrSealed
	}
	key := make([]byte, len(v.barrierKey))
	copy(key, v.barrierKey)
	v.mu.RUnlock()

	var entry secretEntry
	if err := json.Unmarshal(entryBytes, &entry); err != nil {
		return nil, fmt.Errorf("unmarshal entry: %w", err)
	}
	dek, err := decrypt(key, entry.EncryptedDEK)
	if err != nil {
		return nil, fmt.Errorf("decrypt dek: %w", err)
	}
	plaintext, err := decrypt(dek, entry.EncryptedData)
	if err != nil {
		return nil, fmt.Errorf("decrypt data: %w", err)
	}
	var data map[string]string
	if err := json.Unmarshal(plaintext, &data); err != nil {
		return nil, fmt.Errorf("unmarshal data: %w", err)
	}
	return data, nil
}

func (v *Vault) Delete(path string) error {
	v.mu.RLock()
	if v.barrierKey == nil {
		v.mu.RUnlock()
		return ErrSealed
	}
	v.mu.RUnlock()

	return v.store.DeleteSecret(path)
}

// DeletePrefix removes every secret whose path starts with prefix in a
// single underlying-store transaction. Returns the number deleted.
// Empty prefix is rejected to avoid accidentally wiping the vault.
func (v *Vault) DeletePrefix(prefix string) (int, error) {
	v.mu.RLock()
	if v.barrierKey == nil {
		v.mu.RUnlock()
		return 0, ErrSealed
	}
	v.mu.RUnlock()

	if prefix == "" {
		return 0, fmt.Errorf("DeletePrefix: empty prefix not allowed")
	}
	return v.store.DeletePrefix(prefix)
}

// List returns all secret paths matching the given prefix.
// Pass empty string to list all secrets.
func (v *Vault) List(prefix string) ([]string, error) {
	v.mu.RLock()
	if v.barrierKey == nil {
		v.mu.RUnlock()
		return nil, ErrSealed
	}
	v.mu.RUnlock()

	return v.store.ListSecrets(prefix)
}

// --- helpers ---

type secretEntry struct {
	EncryptedData []byte `json:"d"`
	EncryptedDEK  []byte `json:"k"`
}

func (v *Vault) getMeta() (*barrierMeta, error) {
	_, meta, err := v.readBarrier()
	return meta, err
}

// readBarrier reads the encrypted barrier and its metadata in one store call.
func (v *Vault) readBarrier() ([]byte, *barrierMeta, error) {
	encryptedBarrier, metaBytes, err := v.store.GetBarrier()
	if err != nil {
		return nil, nil, fmt.Errorf("read barrier: %w", err)
	}
	if metaBytes == nil {
		return nil, nil, fmt.Errorf("barrier meta not found")
	}
	var meta barrierMeta
	if err := json.Unmarshal(metaBytes, &meta); err != nil {
		return nil, nil, fmt.Errorf("unmarshal meta: %w", err)
	}
	return encryptedBarrier, &meta, nil
}

func (v *Vault) autoUnseal(keyHex string) {
	progress, err := v.Unseal(keyHex)
	if err != nil {
		fmt.Fprintf(os.Stderr, "WARN: auto-unseal failed: %v\n", err)
		return
	}
	if progress.Done {
		log.Printf("Vault auto-unsealed from VAULT_UNSEAL_KEY")
	}
}
