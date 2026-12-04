package vault

import (
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	signingRingPath   = "pki/signing/ring"
	keyAlgorithm      = "EC-P256"
	errDecodeRing     = "decode signing ring: %w"
	legacyPrivatePath = "pki/signing/private"
	legacyPublicPath  = "pki/signing/public"
	// RetireMargin covers what the access-token lifetime does not: auth's
	// reload interval, its jitter and clock skew between replicas.
	RetireMargin = 5 * time.Minute
)

var (
	ErrAlreadyStaged     = errors.New("a signing key is already staged")
	ErrNothingStaged     = errors.New("no signing key is staged")
	ErrPublishWindowOpen = errors.New("the staged key has not been published long enough")
	ErrPreviousStillLive = errors.New("the previous signing key may still have live tokens")
	ErrNoPrevious        = errors.New("there is no previous signing key to retire")
	ErrRetireTooEarly    = errors.New("tokens signed by the previous key may still be live")
	ErrRingChanged       = errors.New("the signing keys changed while this ran; read them again")
	// ErrLegacyStale: a retire was refused, nothing was written, because the old leaves still hold another key.
	ErrLegacyStale = errors.New("the legacy key leaves hold another key than the ring's current one; run mirror-legacy before retire")
	// ErrLegacyNotMirrored: the ring is written and every key is published, but the old leaves still hold the
	// previous key. Repair with POST /api/admin/signing-key/mirror-legacy.
	ErrLegacyNotMirrored = errors.New("the ring is written but the legacy key leaves are not updated; run mirror-legacy to repair")
)

// RingKey is one signing key. Its private half is held only so the key can
// sign (current) or derive auth's email-code key (previous); verifiers need
// only the public half.
type RingKey struct {
	KID        string    `json:"kid"`
	PrivatePEM string    `json:"private"`
	PublicPEM  string    `json:"public"`
	At         time.Time `json:"at"` // when it was staged, promoted or demoted
}

// SigningRing is every platform signing key: the one that signs, the one
// published ahead of use, and the one kept only to verify older tokens.
type SigningRing struct {
	Current     RingKey   `json:"current"`
	Staged      *RingKey  `json:"staged,omitempty"`
	Previous    *RingKey  `json:"previous,omitempty"`
	RetireAfter time.Time `json:"retire_after,omitempty"`
	StagedAt    time.Time `json:"staged_at,omitempty"`
}

// SigningKeyPolicy holds the windows the rotation guards enforce.
type SigningKeyPolicy struct {
	AccessTTL     time.Duration // longest life of a token the platform key signed
	PublishWindow time.Duration // how long a staged key is published before it may sign
}

// RingVault is the part of the vault the ring needs; *Vault is the real one.
type RingVault interface {
	Get(path string) (map[string]string, error)
	Put(path string, data map[string]string) error
	PutIfAbsent(path string, data map[string]string) (bool, error)
	GetVersioned(path string) (map[string]string, SecretVersion, error)
	PutIfVersion(path string, version SecretVersion, data map[string]string) (bool, error)
}

// SigningKeys rotates the platform signing key held in the vault.
type SigningKeys struct {
	v            RingVault
	policy       SigningKeyPolicy
	now          func() time.Time
	generate     func() (priv, pub string, err error)
	mirror       func(RingKey) error
	beforeMirror func()
	beforeWrite  func()
}

func NewSigningKeys(v RingVault, policy SigningKeyPolicy, now func() time.Time) *SigningKeys {
	k := &SigningKeys{v: v, policy: policy, now: now, generate: generatePKI}
	k.mirror = k.mirrorLegacy
	return k
}

// KIDFromPublicPEM is the RFC 7638 thumbprint of an EC public key.
func KIDFromPublicPEM(publicPEM string) (string, error) {
	block, _ := pem.Decode([]byte(publicPEM))
	if block == nil {
		return "", errors.New("invalid public key PEM")
	}
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return "", fmt.Errorf("parse public key: %w", err)
	}
	pub, ok := parsed.(*ecdsa.PublicKey)
	if !ok || pub.Curve.Params().Name != "P-256" {
		return "", errors.New("signing key is not an EC P-256 key")
	}
	point, err := pub.Bytes() // 0x04, then X and Y as 32 bytes each
	if err != nil {
		return "", fmt.Errorf("encode public key: %w", err)
	}
	x := base64.RawURLEncoding.EncodeToString(point[1:33])
	y := base64.RawURLEncoding.EncodeToString(point[33:65])
	sum := sha256.Sum256([]byte(`{"crv":"P-256","kty":"EC","x":"` + x + `","y":"` + y + `"}`))
	return base64.RawURLEncoding.EncodeToString(sum[:]), nil
}

type ringState struct {
	ring    SigningRing
	version SecretVersion // empty while only the legacy leaves exist
}

func (k *SigningKeys) read() (ringState, error) {
	data, version, err := k.v.GetVersioned(signingRingPath)
	if errors.Is(err, ErrNotFound) {
		return k.readLegacy()
	}
	if err != nil {
		return ringState{}, err
	}
	var ring SigningRing
	if err := json.Unmarshal([]byte(data["ring"]), &ring); err != nil {
		return ringState{}, fmt.Errorf(errDecodeRing, err)
	}
	return ringState{ring: ring, version: version}, nil
}

func (k *SigningKeys) readLegacy() (ringState, error) {
	current, err := legacyCurrentKey(k.v)
	if err != nil {
		return ringState{}, err
	}
	return ringState{ring: SigningRing{Current: current}}, nil
}

func legacyCurrentKey(g secretGetter) (RingKey, error) {
	priv, err := g.Get(legacyPrivatePath)
	if err != nil {
		return RingKey{}, fmt.Errorf("read signing key: %w", err)
	}
	pub, err := g.Get(legacyPublicPath)
	if err != nil {
		return RingKey{}, fmt.Errorf("read signing key: %w", err)
	}
	kid, err := KIDFromPublicPEM(pub["key"])
	if err != nil {
		return RingKey{}, err
	}
	return RingKey{KID: kid, PrivatePEM: priv["key"], PublicPEM: pub["key"]}, nil
}

// LoadCurrentKey is the key that signs now, from the ring or, on an install
// that never rotated, the legacy leaves. A ring that cannot be read is an
// error, never a fallback to the legacy key.
func LoadCurrentKey(g secretGetter) (RingKey, error) {
	data, err := g.Get(signingRingPath)
	if errors.Is(err, ErrNotFound) {
		return legacyCurrentKey(g)
	}
	if err != nil {
		return RingKey{}, err
	}
	var ring SigningRing
	if err := json.Unmarshal([]byte(data["ring"]), &ring); err != nil {
		return RingKey{}, fmt.Errorf(errDecodeRing, err)
	}
	return ring.Current, nil
}

// Load returns the ring, or the single legacy key on an install that has
// never rotated.
func (k *SigningKeys) Load() (SigningRing, error) {
	state, err := k.read()
	return state.ring, err
}

func (k *SigningKeys) newKey() (RingKey, error) {
	priv, pub, err := k.generate()
	if err != nil {
		return RingKey{}, err
	}
	kid, err := KIDFromPublicPEM(pub)
	if err != nil {
		return RingKey{}, err
	}
	return RingKey{KID: kid, PrivatePEM: priv, PublicPEM: pub, At: k.now()}, nil
}

// apply reads the ring, lets change edit it, writes it in one compare-and-set
// and only then mirrors a changed current key to the legacy leaves old
// readers use. A failed mirror leaves a ring that already publishes every key.
func (k *SigningKeys) apply(change func(*SigningRing) error) error {
	state, err := k.read()
	if err != nil {
		return err
	}
	ring := state.ring
	currentBefore := ring.Current.KID
	if err := change(&ring); err != nil {
		return err
	}
	if k.beforeWrite != nil {
		k.beforeWrite()
	}
	if err := k.write(state.version, ring); err != nil {
		return err
	}
	if ring.Current.KID != currentBefore {
		if k.beforeMirror != nil {
			k.beforeMirror()
		}
		// Mirror what the ring holds now: a rival step may have replaced the key this step wrote.
		latest, err := k.Load()
		if err != nil {
			return notMirrored(err)
		}
		if err := k.mirror(latest.Current); err != nil {
			return notMirrored(err)
		}
	}
	return nil
}

func (k *SigningKeys) write(version SecretVersion, ring SigningRing) error {
	encoded, err := json.Marshal(ring)
	if err != nil {
		return fmt.Errorf("encode signing ring: %w", err)
	}
	data := map[string]string{"ring": string(encoded)}
	var won bool
	if version == "" {
		won, err = k.v.PutIfAbsent(signingRingPath, data)
	} else {
		won, err = k.v.PutIfVersion(signingRingPath, version, data)
	}
	if err != nil {
		return err
	}
	if !won {
		return ErrRingChanged
	}
	return nil
}

// mirrorLegacy writes the private half then the public one. When the second write fails the first is put
// back, so the leaves old readers use never hold halves of two different keys.
func (k *SigningKeys) mirrorLegacy(key RingKey) error {
	oldPrivate, readErr := k.v.Get(legacyPrivatePath)
	if err := k.v.Put(legacyPrivatePath, legacyLeaf(key.PrivatePEM)); err != nil {
		return err
	}
	if err := k.v.Put(legacyPublicPath, legacyLeaf(key.PublicPEM)); err != nil {
		if readErr == nil {
			if restoreErr := k.v.Put(legacyPrivatePath, oldPrivate); restoreErr != nil {
				return fmt.Errorf("%w; restoring the private leaf also failed: %v", err, restoreErr)
			}
		}
		return err
	}
	return nil
}

// IsSigningRingPath: the vault path of the ring itself, which only the rotation routes may change.
func IsSigningRingPath(path string) bool { return path == signingRingPath }

// CoversSigningRing: a delete of every secret under prefix would remove the ring.
func CoversSigningRing(prefix string) bool { return strings.HasPrefix(signingRingPath, prefix) }

// legacyMatches refuses while the legacy public leaf holds a key other than the ring's current one.
func (k *SigningKeys) legacyMatches(current RingKey) error {
	leaf, err := k.v.Get(legacyPublicPath)
	if errors.Is(err, ErrNotFound) {
		return ErrLegacyStale
	}
	if err != nil {
		return fmt.Errorf("read legacy signing key: %w", err)
	}
	kid, err := KIDFromPublicPEM(leaf["key"])
	if err != nil || kid != current.KID {
		return ErrLegacyStale
	}
	return nil
}

func legacyLeaf(pemText string) map[string]string {
	return map[string]string{"key": pemText, "algorithm": keyAlgorithm}
}

// MirrorLegacy repairs the legacy leaves from the ring's current key.
func (k *SigningKeys) MirrorLegacy() error {
	ring, err := k.Load()
	if err != nil {
		return err
	}
	return k.mirror(ring.Current)
}

func (k *SigningKeys) previousLive(ring *SigningRing) bool {
	return ring.Previous != nil && k.now().Before(ring.RetireAfter)
}

// Stage publishes a new key without signing with it yet.
func (k *SigningKeys) Stage() error {
	key, err := k.newKey()
	if err != nil {
		return err
	}
	return k.apply(func(ring *SigningRing) error {
		if ring.Staged != nil {
			return ErrAlreadyStaged
		}
		if k.previousLive(ring) {
			return ErrPreviousStillLive
		}
		ring.Staged = &key
		ring.StagedAt = key.At
		return nil
	})
}

// Promote makes the staged key sign and keeps the old one to verify.
func (k *SigningKeys) Promote() error {
	return k.apply(func(ring *SigningRing) error {
		if ring.Staged == nil {
			return ErrNothingStaged
		}
		if k.now().Before(ring.StagedAt.Add(k.policy.PublishWindow)) {
			return ErrPublishWindowOpen
		}
		if k.previousLive(ring) {
			return ErrPreviousStillLive
		}
		old := ring.Current
		old.At = k.now()
		promoted := *ring.Staged
		promoted.At = k.now()
		ring.Current, ring.Previous, ring.Staged = promoted, &old, nil
		ring.StagedAt = time.Time{}
		ring.RetireAfter = k.now().Add(k.policy.AccessTTL + RetireMargin)
		return nil
	})
}

// Retire drops the previous key once no token it signed can still be live.
func (k *SigningKeys) Retire() error {
	ring, err := k.Load()
	if err != nil {
		return err
	}
	if ring.Previous != nil {
		// Once the previous key is gone, the legacy leaves must not still hold it.
		if err := k.legacyMatches(ring.Current); err != nil {
			return err
		}
	}
	return k.apply(func(ring *SigningRing) error {
		if ring.Previous == nil {
			return ErrNoPrevious
		}
		if k.previousLive(ring) {
			return ErrRetireTooEarly
		}
		ring.Previous, ring.RetireAfter = nil, time.Time{}
		return nil
	})
}

// Emergency replaces the key at once and drops every other: all access tokens
// stop verifying. Clients refresh without the user noticing.
func (k *SigningKeys) Emergency() error {
	key, err := k.newKey()
	if err != nil {
		return err
	}
	return k.apply(func(ring *SigningRing) error {
		*ring = SigningRing{Current: key}
		return nil
	})
}

// KeyStatus names a key without any key material.
type KeyStatus struct {
	KID string    `json:"kid"`
	At  time.Time `json:"at"`
}

// RingStatus is what an operator may see.
type RingStatus struct {
	Current     KeyStatus  `json:"current"`
	Staged      *KeyStatus `json:"staged,omitempty"`
	Previous    *KeyStatus `json:"previous,omitempty"`
	RetireAfter time.Time  `json:"retire_after,omitempty"`
}

func (k *SigningKeys) Status() (RingStatus, error) {
	ring, err := k.Load()
	if err != nil {
		return RingStatus{}, err
	}
	status := RingStatus{Current: KeyStatus{ring.Current.KID, ring.Current.At}, RetireAfter: ring.RetireAfter}
	if ring.Staged != nil {
		status.Staged = &KeyStatus{ring.Staged.KID, ring.Staged.At}
	}
	if ring.Previous != nil {
		status.Previous = &KeyStatus{ring.Previous.KID, ring.Previous.At}
	}
	return status, nil
}

func notMirrored(cause error) error { return fmt.Errorf("%w: %v", ErrLegacyNotMirrored, cause) }
