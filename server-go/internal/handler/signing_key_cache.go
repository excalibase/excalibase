package handler

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/excalibase/provisioning-poc/internal/storage"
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

// errKeysUnavailable is a token that could not be judged, not a bad one.
var errKeysUnavailable = errors.New("the signing keys could not be read")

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
	// unread is set while the last refresh failed.
	unread bool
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
	if c.lastRefreshFailed() {
		return nil, fmt.Errorf("%w: a key id not among those held", errKeysUnavailable)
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
		return nil, fmt.Errorf("%w: none are loaded", errKeysUnavailable)
	}
	if c.now().Sub(c.loaded) >= verifierKeysMaxStale {
		return nil, fmt.Errorf("%w: those held are too old to trust", errKeysUnavailable)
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
	keys, err := storage.Within(context.Background(), callLookupTimeout, func(context.Context) ([]vault.PublicKey, error) {
		return vault.LoadPublicKeys(c.vault)
	})
	c.unread = err != nil
	if err != nil {
		log.Printf("WARN: signing keys not refreshed, keeping the %d held: %v", len(c.keys), err)
		return
	}
	c.keys, c.loaded = keys, c.attempted
}

func (c *verifierKeys) lastRefreshFailed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.unread
}
