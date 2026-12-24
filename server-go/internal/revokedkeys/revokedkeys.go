// Package revokedkeys is the revoked list (EXC-1221): the API keys revoked
// recently enough that a token they made may still be alive. Every copy holds it
// in memory and rereads it, so a request only looks and never waits. Only a row
// on the list refuses a token.
package revokedkeys

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/sdkkeys"
)

const (
	// readEvery is how often a copy rereads the list.
	readEvery = 5 * time.Second
	// clockSkew is how far auth's clock may run ahead of the platform's.
	clockSkew = 30 * time.Second
	// keptPast is how long a row outlives the longest token.
	keptPast = 5 * time.Minute
	// sweepEvery is one sweep of old rows per this many reads.
	sweepEvery = 60
)

// running is the list this process keeps current, the one the metric speaks of.
var running atomic.Pointer[List]

var _ = promauto.NewGaugeFunc(prometheus.GaugeOpts{
	Name: "excalibase_apikey_revoked_list_age_seconds",
	Help: "Seconds since this copy last read the list of revoked API keys.",
}, func() float64 {
	if list := running.Load(); list != nil {
		return list.Age().Seconds()
	}
	return 0
})

// ErrNotListed is a revoke auth did but the list does not have: the key makes no
// new token, those it made keep working until they expire. Revoking again lists it.
var ErrNotListed = errors.New("the key is revoked but its tokens are not refused yet")

// Store keeps the rows for every copy of the platform.
type Store interface {
	// RecordRevokedAPIKey writes the row, or moves it to the later time.
	RecordRevokedAPIKey(ctx context.Context, row domain.RevokedAPIKey) error
	// RevokedAPIKeys lists the keys revoked at or after since.
	RevokedAPIKeys(ctx context.Context, since time.Time) ([]domain.RevokedAPIKey, error)
	// SweepRevokedAPIKeys drops the rows from before a time.
	SweepRevokedAPIKeys(ctx context.Context, before time.Time) error
}

type key struct {
	project string
	id      int64
}

// List is this copy's memory of the rows.
type List struct {
	store    Store
	lifetime time.Duration
	now      func() time.Time

	mu        sync.RWMutex
	rows      map[key]time.Time
	startedAt time.Time
	readAt    time.Time
}

// New makes an empty list; lifetime is the longest a token a key made can live.
func New(store Store, lifetime time.Duration) *List {
	return &List{store: store, lifetime: lifetime, now: time.Now, rows: map[key]time.Time{}, startedAt: time.Now()}
}

// Since is the oldest revoke a living token can still need.
func (l *List) Since() time.Time { return l.now().Add(-l.lifetime - keptPast) }

// Read takes the rows from the store.
func (l *List) Read(ctx context.Context) ([]domain.RevokedAPIKey, error) {
	return l.store.RevokedAPIKeys(ctx, l.Since())
}

// Refresh replaces the memory with the rows; a failed read keeps what is held.
func (l *List) Refresh(ctx context.Context) error {
	read, err := l.Read(ctx)
	if err != nil {
		return fmt.Errorf("read the revoked key list: %w", err)
	}
	rows := make(map[key]time.Time, len(read))
	for _, row := range read {
		rows[key{row.ProjectID, row.KeyID}] = row.RevokedAt
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rows, l.readAt = rows, l.now()
	return nil
}

// Age is how long ago the list was last read, or since the start if never.
func (l *List) Age() time.Duration {
	l.mu.RLock()
	defer l.mu.RUnlock()
	if l.readAt.IsZero() {
		return l.now().Sub(l.startedAt)
	}
	return l.now().Sub(l.readAt)
}

// Revoked reports whether a token of this key, issued at issuedAt, is refused.
// A token issued after the revoke belongs to another key that got the same
// number after a restore.
func (l *List) Revoked(projectID string, keyID int64, issuedAt time.Time) bool {
	l.mu.RLock()
	defer l.mu.RUnlock()
	at, listed := l.rows[key{projectID, keyID}]
	return listed && !issuedAt.After(at.Add(clockSkew))
}

func (l *List) add(row domain.RevokedAPIKey) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rows[key{row.ProjectID, row.KeyID}] = row.RevokedAt
}

func (l *List) sweep(ctx context.Context) {
	if err := l.store.SweepRevokedAPIKeys(ctx, l.Since()); err != nil {
		log.Printf("WARN: sweep of the revoked key list: %v", err)
	}
}

// Run rereads the list until ctx ends, and sweeps old rows now and then.
func (l *List) Run(ctx context.Context) {
	running.Store(l)
	ticker := time.NewTicker(readEvery)
	defer ticker.Stop()
	for reads := 0; ; reads++ {
		if err := l.Refresh(ctx); err != nil && reads%sweepEvery == 0 {
			log.Printf("WARN: %v", err)
		}
		if reads%sweepEvery == 0 {
			l.sweep(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Manager is the SDK key client of excalibase-auth.
type Manager interface {
	List(ctx context.Context, orgSlug, projectID string) ([]sdkkeys.Key, error)
	Create(ctx context.Context, orgSlug, projectID string, req sdkkeys.CreateRequest) (*sdkkeys.CreatedKey, error)
	Revoke(ctx context.Context, orgSlug, projectID string, keyID int64) error
}

type recording struct {
	Manager
	list *List
}

// Recording puts every revoke made through keys on the list, after auth made it:
// a row for a key auth still honours would refuse the tokens of a live key.
func Recording(keys Manager, list *List) Manager {
	if keys == nil || list == nil {
		return keys
	}
	return recording{Manager: keys, list: list}
}

func (r recording) Revoke(ctx context.Context, orgSlug, projectID string, keyID int64) error {
	if err := r.Manager.Revoke(ctx, orgSlug, projectID, keyID); err != nil {
		return err
	}
	row := domain.RevokedAPIKey{ProjectID: projectID, KeyID: keyID, RevokedAt: r.list.now().UTC()}
	// The caller going away must not leave a revoked key off the list.
	if err := r.list.store.RecordRevokedAPIKey(context.WithoutCancel(ctx), row); err != nil {
		log.Printf("ERROR: sdk key %d is revoked but not on the revoked list: %v", keyID, err)
		return fmt.Errorf("%w: %w", ErrNotListed, err)
	}
	r.list.add(row)
	return nil
}
