package auth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// ServiceAccountKeyPrefix starts every service account key ID and the bearer string built from it:
// "EXSK<id>.<secret>". It differs from AccessKeyPrefix, so a key ID names one table.
const ServiceAccountKeyPrefix = domain.ServiceAccountKeyPrefix

// Refusals of VerifyServiceAccountKey. The first three are told apart only where the access key path
// tells them apart.
var (
	// ErrServiceAccountKeyRefused covers a malformed, unknown, revoked or wrongly signed key. It spends one of
	// the caller's failures.
	ErrServiceAccountKeyRefused = errors.New("service account key refused")
	// ErrServiceAccountKeyExpired is named only to a caller that holds the right secret, and spends nothing.
	ErrServiceAccountKeyExpired = errors.New("service account key expired")
	// ErrServiceAccountInactive is a right secret whose account is disabled or whose org's owner is
	// suspended. It spends nothing.
	ErrServiceAccountInactive = errors.New("service account is not active")
	// ErrServiceAccountKeyFailures means the caller's network is out of failures.
	ErrServiceAccountKeyFailures = errors.New("too many failed service account key attempts")
)

// ServiceAccountKey is a freshly minted key. Raw exists only in the response that creates the key.
type ServiceAccountKey struct {
	KeyID  string
	Secret string
	Raw    string
}

// GenerateServiceAccountKey mints an ID and a secret from the system CSPRNG, in the access key format.
func GenerateServiceAccountKey() (ServiceAccountKey, error) {
	id := make([]byte, accessKeyIDBytes)
	secret := make([]byte, accessKeySecretBytes)
	if _, err := rand.Read(id); err != nil {
		return ServiceAccountKey{}, fmt.Errorf("generate service account key id: %w", err)
	}
	if _, err := rand.Read(secret); err != nil {
		return ServiceAccountKey{}, fmt.Errorf("generate service account key secret: %w", err)
	}
	keyID := ServiceAccountKeyPrefix + idEncoding.EncodeToString(id)
	encoded := base64.RawURLEncoding.EncodeToString(secret)
	return ServiceAccountKey{KeyID: keyID, Secret: encoded, Raw: keyID + accessKeySepChar + encoded}, nil
}

// ParseServiceAccountKey splits a bearer string into its ID and secret. It accepts only the exact shape
// GenerateServiceAccountKey writes.
func ParseServiceAccountKey(raw string) (keyID, secret string, ok bool) {
	keyID, secret, found := strings.Cut(raw, accessKeySepChar)
	if !found || !ValidServiceAccountKeyID(keyID) || !validSecret(secret) {
		return "", "", false
	}
	return keyID, secret, true
}

// IsServiceAccountKeyShaped reports whether a bearer string claims to be a service account key.
func IsServiceAccountKeyShaped(raw string) bool {
	return strings.HasPrefix(raw, ServiceAccountKeyPrefix)
}

// ValidServiceAccountKeyID reports whether id has the exact shape GenerateServiceAccountKey writes.
func ValidServiceAccountKeyID(id string) bool {
	suffix, found := strings.CutPrefix(id, ServiceAccountKeyPrefix)
	return found && validKeyID(AccessKeyPrefix+suffix)
}

// ServiceAccountKeyLookup finds a service account key by its public ID, with the standing of its account.
type ServiceAccountKeyLookup interface {
	FindServiceAccountKeyByID(ctx context.Context, keyID string) (*domain.ServiceAccountKey, error)
}

// ServiceAccountIdentity is who a verified key acts as.
type ServiceAccountIdentity struct {
	AccountID string
	OrgID     string
	KeyID     string
}

// VerifyServiceAccountKey judges a presented service account key the way an access key is judged: the same
// secret hash, a dummy compare when the ID is unknown so it costs the same as a wrong secret, and the same
// failure budget per network (addr is clientaddr.Network of the caller; a nil guard disables it). A key that
// verifies spends nothing. A lookup the database could not answer returns an error satisfying
// storage.IsUnavailable and is neither a refusal nor a failure. Nothing that does not resolve is allowed.
func VerifyServiceAccountKey(ctx context.Context, lookup ServiceAccountKeyLookup, guard FailureGuard, addr, raw string, now time.Time) (*ServiceAccountIdentity, error) {
	return VerifyServiceAccountKeyRecorded(ctx, lookup, guard, nil, addr, raw, now)
}

// VerifyServiceAccountKeyRecorded is VerifyServiceAccountKey that also hands a refused key to recorder, as a
// refused access key is (nil records nothing).
func VerifyServiceAccountKeyRecorded(ctx context.Context, lookup ServiceAccountKeyLookup, guard FailureGuard, recorder FailedKeyRecorder, addr, raw string, now time.Time) (*ServiceAccountIdentity, error) {
	key, known, err := resolveServiceAccountKey(ctx, lookup, raw)
	if err != nil {
		return nil, err
	}
	if key == nil {
		if recorder != nil {
			keyID, _, _ := ParseServiceAccountKey(raw)
			recorder.Record(ctx, keyID, addr, known)
		}
		if guard != nil && !guard.Failed(ctx, addr) {
			return nil, ErrServiceAccountKeyFailures
		}
		return nil, ErrServiceAccountKeyRefused
	}
	switch {
	case key.ExpiredAt(now):
		return nil, ErrServiceAccountKeyExpired
	case key.AccountDisabled || key.OrgSuspended || key.MakerSuspended:
		return nil, ErrServiceAccountInactive
	}
	recordServiceAccountKeyUse(ctx, lookup, key, now)
	return &ServiceAccountIdentity{AccountID: key.ServiceAccountID, OrgID: key.OrgID, KeyID: key.KeyID}, nil
}

// resolveServiceAccountKey returns the stored key when raw names a key that is not revoked and carries its
// secret, and nil when anything is wrong with it; known is whether a stored key has the ID. A non-nil error
// means the database could not answer.
func resolveServiceAccountKey(ctx context.Context, lookup ServiceAccountKeyLookup, raw string) (key *domain.ServiceAccountKey, known bool, err error) {
	keyID, secret, ok := ParseServiceAccountKey(raw)
	if !ok || lookup == nil {
		return nil, false, nil
	}
	key, err = storage.Within(ctx, lookupTimeout, func(ctx context.Context) (*domain.ServiceAccountKey, error) {
		return lookup.FindServiceAccountKeyByID(ctx, keyID)
	})
	if storage.IsUnavailable(err) {
		return nil, false, err
	}
	stored := dummySecretHash
	if key != nil && err == nil {
		stored = key.SecretHash
	}
	verified := VerifyAccessKeySecret(secret, stored)
	if key == nil || err != nil || !verified || key.IsRevoked() {
		return nil, key != nil && err == nil, nil
	}
	return key, true, nil
}
