package cpclient

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"sync"
	"time"
)

const (
	defaultKeyPullTimeout = 30 * time.Second
	defaultMaxStale       = 2 * time.Minute
)

var (
	keyIDShape       = regexp.MustCompile(`^sshk_[0-9a-f]{32}$`)
	fingerprintShape = regexp.MustCompile(`^SHA256:[A-Za-z0-9+/]{43}$`)
	cursorShape      = regexp.MustCompile(`^[0-9]{1,20}$`)
)

// KeyChange is one key in a pull: public data only.
type KeyChange struct {
	ID          string     `json:"id"`
	Fingerprint string     `json:"fingerprint"`
	ExpiresAt   *time.Time `json:"expiresAt"`
	// Revoked marks a tombstone: the id leaves the copy.
	Revoked bool `json:"revoked"`
}

// KeyPage is one pull: a snapshot replaces the copy, otherwise the keys are
// changes applied in order. Cursor is the next pull's after.
type KeyPage struct {
	Cursor   string       `json:"cursor"`
	Snapshot bool         `json:"snapshot"`
	Keys     *[]KeyChange `json:"keys"`
}

// Keys pulls the changes since after, or a snapshot when after is empty. An
// answer with a bad cursor, no key list or any malformed key is an error.
func (c *Client) Keys(ctx context.Context, after string) (KeyPage, error) {
	query := url.Values{}
	if after != "" {
		query.Set("after", after)
	}
	var page KeyPage
	if err := c.call(ctx, http.MethodGet, pathKeys, query, nil, maxKeysReply, &page); err != nil {
		return KeyPage{}, err
	}
	if !cursorShape.MatchString(page.Cursor) || page.Keys == nil {
		return KeyPage{}, fmt.Errorf("key list: %w", errBadAnswer)
	}
	for _, key := range *page.Keys {
		if !keyIDShape.MatchString(key.ID) || !fingerprintShape.MatchString(key.Fingerprint) {
			return KeyPage{}, fmt.Errorf("key list: %w", errBadAnswer)
		}
	}
	return page, nil
}

// KeyCacheConfig tunes the cache; zero values take the defaults.
type KeyCacheConfig struct {
	// MaxStale is how long the copy is trusted after the last good pull;
	// past it every login is refused.
	MaxStale time.Duration
	Now      func() time.Time
	Logger   *slog.Logger
}

type keyPuller interface {
	Keys(ctx context.Context, after string) (KeyPage, error)
}

type cachedKey struct {
	fingerprint string
	expiresAt   *time.Time
}

// keyCopy is one immutable state of the copy: keys by id, the ids under
// each fingerprint, and the cursor that produced it.
type keyCopy struct {
	byID          map[string]cachedKey
	byFingerprint map[string][]string
	cursor        string
}

// KeyCache is the bastion's copy of the active keys, keyed by key id so a
// re-added key never loses to the old id's tombstone. It answers logins
// from memory and refuses every login once no pull has succeeded for
// MaxStale (fail closed).
type KeyCache struct {
	source   keyPuller
	maxStale time.Duration
	now      func() time.Time
	logger   *slog.Logger

	mu       sync.RWMutex
	current  keyCopy
	pulledAt time.Time
	stale    bool
}

// NewKeyCache builds an empty cache over source; it refuses every login
// until the first pull succeeds.
func NewKeyCache(source keyPuller, cfg KeyCacheConfig) *KeyCache {
	k := &KeyCache{source: source, maxStale: cfg.MaxStale, now: cfg.Now, logger: cfg.Logger,
		current: keyCopy{byID: map[string]cachedKey{}, byFingerprint: map[string][]string{}}}
	if k.maxStale <= 0 {
		k.maxStale = defaultMaxStale
	}
	if k.now == nil {
		k.now = time.Now
	}
	if k.logger == nil {
		k.logger = slog.New(slog.DiscardHandler)
	}
	return k
}

// KeyIDFor is the one active, unexpired key id for fingerprint, while the
// copy is fresh. A fingerprint two active ids share is refused.
func (k *KeyCache) KeyIDFor(fingerprint string) (string, bool) {
	k.mu.RLock()
	defer k.mu.RUnlock()
	now := k.now()
	if !k.freshAt(now) {
		return "", false
	}
	found := ""
	for _, id := range k.current.byFingerprint[fingerprint] {
		key := k.current.byID[id]
		if key.expiresAt != nil && !now.Before(*key.expiresAt) {
			continue
		}
		if found != "" {
			return "", false
		}
		found = id
	}
	return found, found != ""
}

func (k *KeyCache) freshAt(now time.Time) bool {
	return !k.pulledAt.IsZero() && now.Sub(k.pulledAt) <= k.maxStale
}

// Pull fetches once and applies the answer; a failed pull changes nothing
// and, once the copy is stale, is logged as an error.
func (k *KeyCache) Pull(ctx context.Context) error {
	k.mu.RLock()
	cursor := k.current.cursor
	k.mu.RUnlock()
	ctx, cancel := context.WithTimeout(ctx, defaultKeyPullTimeout)
	defer cancel()
	page, err := k.source.Keys(ctx, cursor)
	if err != nil {
		k.pullFailed(err)
		return err
	}
	k.mu.Lock()
	k.current = k.current.apply(page)
	k.pulledAt = k.now()
	recovered := k.stale
	k.stale = false
	k.mu.Unlock()
	if recovered {
		k.logger.Warn("ssh key list fresh again: logins accepted")
	}
	return nil
}

func (k *KeyCache) pullFailed(err error) {
	k.mu.Lock()
	now := k.now()
	stale := !k.freshAt(now)
	k.stale = stale
	since := k.pulledAt
	k.mu.Unlock()
	if stale {
		k.logger.Error("ssh key list stale: every login refused until a pull succeeds", "error", err.Error(), "last_good_pull", since)
		return
	}
	k.logger.Warn("ssh key list pull failed", "error", err.Error())
}

// Run pulls now and then every interval until ctx ends.
func (k *KeyCache) Run(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		_ = k.Pull(ctx)
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return
		}
	}
}

// apply returns the copy after page; the receiver is never changed.
func (c keyCopy) apply(page KeyPage) keyCopy {
	byID := map[string]cachedKey{}
	if !page.Snapshot {
		for id, key := range c.byID {
			byID[id] = key
		}
	}
	for _, change := range *page.Keys {
		if change.Revoked {
			delete(byID, change.ID)
			continue
		}
		byID[change.ID] = cachedKey{fingerprint: change.Fingerprint, expiresAt: change.ExpiresAt}
	}
	byFingerprint := make(map[string][]string, len(byID))
	for id, key := range byID {
		byFingerprint[key.fingerprint] = append(byFingerprint[key.fingerprint], id)
	}
	return keyCopy{byID: byID, byFingerprint: byFingerprint, cursor: page.Cursor}
}
