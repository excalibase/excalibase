package handler

import (
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/excalibase/provisioning-poc/pkg/vault"
)

const (
	// verifierKeysTTL bounds how long a retired signing key is still trusted here (EXC-17).
	verifierKeysTTL = 30 * time.Second
	// verifierKeysRetryGap bounds how often tokens naming an unknown kid can reach the vault.
	verifierKeysRetryGap = 10 * time.Second
	// verifierKeysMaxStale is how long keys that cannot be refreshed are still trusted. Past it every token is
	// refused: after an emergency a retired key must not verify forever behind a vault outage. Five minutes
	// rides out a vault restart and a leader election, and bounds the worst case of this verifier.
	verifierKeysMaxStale = 5 * time.Minute
)

type keyReader interface {
	Get(path string) (map[string]string, error)
}

// verifierKeys holds the platform's published token-verification keys for the
// function gateway: every key in the ring, picked by the token's kid.
type verifierKeys struct {
	vault    keyReader
	ttl      time.Duration
	retryGap time.Duration
	now      func() time.Time

	mu        sync.Mutex
	keys      []vault.PublicKey
	loaded    time.Time
	attempted time.Time
}

func newVerifierKeys(reader keyReader, ttl, retryGap time.Duration, now func() time.Time) *verifierKeys {
	return &verifierKeys{vault: reader, ttl: ttl, retryGap: retryGap, now: now}
}

// keyfunc is the jwt.Keyfunc: the key a token's kid names, every key for a
// token with no kid (minted before kids existed), and an error for a kid no
// published key has.
func (c *verifierKeys) keyfunc(token *jwt.Token) (any, error) {
	if _, ok := token.Method.(*jwt.SigningMethodECDSA); !ok {
		return nil, fmt.Errorf("unexpected signing method %v", token.Header["alg"])
	}
	kid, _ := token.Header["kid"].(string)
	keys, err := c.keysFor(kid)
	if err != nil {
		return nil, err
	}
	if kid == "" {
		set := jwt.VerificationKeySet{Keys: make([]jwt.VerificationKey, 0, len(keys))}
		for _, key := range keys {
			set.Keys = append(set.Keys, key.Key)
		}
		return set, nil
	}
	for _, key := range keys {
		if key.KID == kid {
			return key.Key, nil
		}
	}
	return nil, errors.New("no published signing key has that kid")
}

func (c *verifierKeys) keysFor(kid string) ([]vault.PublicKey, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	canTry := c.attempted.IsZero() || now.Sub(c.attempted) >= c.retryGap
	switch {
	case c.keys == nil && canTry:
		c.refresh()
	case now.Sub(c.loaded) >= c.ttl && canTry:
		c.refresh()
	case kid != "" && !c.holds(kid) && canTry:
		c.refresh()
	}
	if len(c.keys) == 0 {
		return nil, errors.New("no signing keys are loaded")
	}
	if c.now().Sub(c.loaded) >= verifierKeysMaxStale {
		return nil, errors.New("the signing keys are too old to trust and could not be refreshed")
	}
	return c.keys, nil
}

func (c *verifierKeys) holds(kid string) bool {
	for _, key := range c.keys {
		if key.KID == kid {
			return true
		}
	}
	return false
}

// refresh keeps the keys held when the vault cannot be read: a blip must not
// take verification down, and nothing is trusted that was not published.
func (c *verifierKeys) refresh() {
	c.attempted = c.now()
	keys, err := vault.LoadPublicKeys(c.vault)
	if err != nil {
		log.Printf("WARN: signing keys not refreshed, keeping the %d held: %v", len(c.keys), err)
		return
	}
	c.keys, c.loaded = keys, c.attempted
}
