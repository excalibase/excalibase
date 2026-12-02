package vault

import (
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
)

// PublicKey is one published verification key.
type PublicKey struct {
	KID string
	Key *ecdsa.PublicKey
}

type secretGetter interface {
	Get(path string) (map[string]string, error)
}

// LoadPublicKeys returns every key a token may verify against: the current,
// the staged and the previous. A vault that never rotated has only the legacy
// leaf; a ring that cannot be read is an error, never a fallback to it.
func LoadPublicKeys(vault secretGetter) ([]PublicKey, error) {
	data, err := vault.Get(signingRingPath)
	if errors.Is(err, ErrNotFound) {
		return legacyPublicKeys(vault)
	}
	if err != nil {
		return nil, err
	}
	var ring SigningRing
	if err := json.Unmarshal([]byte(data["ring"]), &ring); err != nil {
		return nil, fmt.Errorf("decode signing ring: %w", err)
	}
	pems := []string{ring.Current.PublicPEM}
	for _, key := range []*RingKey{ring.Staged, ring.Previous} {
		if key != nil {
			pems = append(pems, key.PublicPEM)
		}
	}
	return parsePublicKeys(pems)
}

func legacyPublicKeys(vault secretGetter) ([]PublicKey, error) {
	data, err := vault.Get(legacyPublicPath)
	if err != nil {
		return nil, err
	}
	return parsePublicKeys([]string{data["key"]})
}

func parsePublicKeys(pems []string) ([]PublicKey, error) {
	keys := make([]PublicKey, 0, len(pems))
	for _, publicPEM := range pems {
		kid, err := KIDFromPublicPEM(publicPEM)
		if err != nil {
			return nil, err
		}
		block, _ := pem.Decode([]byte(publicPEM))
		parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("parse public key: %w", err)
		}
		pub, ok := parsed.(*ecdsa.PublicKey)
		if !ok {
			return nil, errors.New("signing key is not ECDSA")
		}
		keys = append(keys, PublicKey{KID: kid, Key: pub})
	}
	return keys, nil
}
