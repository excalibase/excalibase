// Package revokedkeys is the revoked list (EXC-1221): the API keys revoked and
// the app sign-ins ended (EXC-1325) recently enough that a token of theirs may
// still be alive. Every copy holds it in memory and rereads it, so a request
// only looks and never waits. Only a row on the list refuses a token.
package revokedkeys

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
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
	// keptPast is how long past the longest token a row is still read. Rows are kept for the life of the
	// project: a restore applies them again (EXC-1292).
	keptPast = 5 * time.Minute
	// logEvery is one warning per this many failed reads.
	logEvery = 60
	// storeTimeLimit is how long a write or one read of a reread waits for the database.
	storeTimeLimit = 2 * time.Second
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

// ErrNotListed is a revoke that was not started: the list could not be written,
// so nothing changed and Revoke can be pressed again.
var ErrNotListed = errors.New("the revoked key list could not be written")

// Store keeps the rows for every copy of the platform.
type Store interface {
	// RecordRevokedAPIKey writes the row, or moves it to the later time, and
	// says whether the key was not on the list before.
	RecordRevokedAPIKey(ctx context.Context, row domain.RevokedAPIKey) (bool, error)
	// RemoveRevokedAPIKey drops the row if it still has this very time.
	RemoveRevokedAPIKey(ctx context.Context, row domain.RevokedAPIKey) error
	// RevokedAPIKeys lists the keys revoked at or after since.
	RevokedAPIKeys(ctx context.Context, since time.Time) ([]domain.RevokedAPIKey, error)
	// RecordEndedSessions writes every id or none, never moving a row to an
	// earlier time, and may delete rows expired at now.
	RecordEndedSessions(ctx context.Context, projectID string, sessionIDs []string, expiresAt, now time.Time) error
	// EndedSessions lists the sign-ins whose rows have not expired at now.
	EndedSessions(ctx context.Context, now time.Time) ([]domain.EndedSession, error)
}

type key struct {
	project string
	id      int64
}

// List is this copy's memory of the rows.
type List struct {
	store     Store
	lifetime  time.Duration
	timeLimit time.Duration
	now       func() time.Time

	mu        sync.RWMutex
	rows      map[key]time.Time
	sessions  map[session]time.Time
	startedAt time.Time
	readAt    time.Time
}

// New makes an empty list; lifetime is the longest a token a key made can live.
func New(store Store, lifetime time.Duration) *List {
	return &List{store: store, lifetime: lifetime, now: time.Now, timeLimit: storeTimeLimit,
		rows: map[key]time.Time{}, sessions: map[session]time.Time{}, startedAt: time.Now()}
}

// Since is the oldest revoke a living token can still need.
func (l *List) Since() time.Time { return l.now().Add(-l.lifetime - keptPast) }

// Read takes the rows from the store.
func (l *List) Read(ctx context.Context) ([]domain.RevokedAPIKey, error) {
	return l.store.RevokedAPIKeys(ctx, l.Since())
}

// Refresh rereads both parts of the list; one that cannot be read keeps what is
// held and does not stop the other. The age counts from a read of both.
func (l *List) Refresh(ctx context.Context) error {
	if err := errors.Join(l.refreshKeys(ctx), l.refreshSessions(ctx)); err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.readAt = l.now()
	return nil
}

// refreshKeys replaces the held keys with the rows.
func (l *List) refreshKeys(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, l.timeLimit)
	defer cancel()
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
	l.rows = rows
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
	if at := l.rows[key{row.ProjectID, row.KeyID}]; row.RevokedAt.After(at) {
		l.rows[key{row.ProjectID, row.KeyID}] = row.RevokedAt
	}
}

// remove takes back a row this copy wrote for a revoke auth refused.
func (l *List) remove(ctx context.Context, row domain.RevokedAPIKey) {
	if err := l.store.RemoveRevokedAPIKey(ctx, row); err != nil {
		log.Printf("ERROR: sdk key %d was not revoked and is still on the revoked list: %v", row.KeyID, err)
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.rows[key{row.ProjectID, row.KeyID}].Equal(row.RevokedAt) {
		delete(l.rows, key{row.ProjectID, row.KeyID})
	}
}

// record puts the key on the list as revoked now.
func (l *List) record(ctx context.Context, projectID string, keyID int64) (domain.RevokedAPIKey, bool, error) {
	// The database keeps microseconds; remove compares the time.
	row := domain.RevokedAPIKey{ProjectID: projectID, KeyID: keyID, RevokedAt: l.now().UTC().Truncate(time.Microsecond)}
	added, err := l.store.RecordRevokedAPIKey(ctx, row)
	if err != nil {
		return row, false, err
	}
	l.add(row)
	return row, added, nil
}

// Start reads the list once, for at most limit, so a new copy knows it before it
// serves, then keeps it current until ctx ends. It starts without it if it must.
func (l *List) Start(ctx context.Context, limit time.Duration) {
	first, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	if err := l.Refresh(first); err != nil {
		log.Printf("WARN: %v", err)
	}
	go l.Run(ctx)
}

// Run rereads the list until ctx ends.
func (l *List) Run(ctx context.Context) {
	running.Store(l)
	ticker := time.NewTicker(readEvery)
	defer ticker.Stop()
	for reads := 0; ; reads++ {
		if err := l.Refresh(ctx); err != nil && reads%logEvery == 0 {
			log.Printf("WARN: %v", err)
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

// Recording puts every revoke made through keys on the list before auth is
// asked: a server that dies in between leaves the old tokens refused and the key
// on the page, never a revoked key whose tokens still work. Only a definite
// refusal of auth takes the row off again.
func Recording(keys Manager, list *List) Manager {
	if keys == nil || list == nil {
		return keys
	}
	return recording{Manager: keys, list: list}
}

func (r recording) Revoke(ctx context.Context, orgSlug, projectID string, keyID int64) error {
	// The caller going away must not stop a revoke halfway.
	kept := context.WithoutCancel(ctx)
	row, added, err := r.list.record(kept, projectID, keyID)
	if err != nil {
		log.Printf("ERROR: sdk key %d is not revoked, the revoked list could not be written: %v", keyID, err)
		return fmt.Errorf("%w: %w", ErrNotListed, err)
	}
	if err := r.Manager.Revoke(ctx, orgSlug, projectID, keyID); err != nil {
		var refused *sdkkeys.RefusedError
		// "Not found" says the project is not served just now, not that the key is gone: the row stays.
		if added && errors.As(err, &refused) && refused.Status != http.StatusNotFound {
			r.list.remove(kept, row)
		}
		return err
	}
	// Tokens made while auth was asked are covered too. The first row stands if
	// this write fails.
	if _, _, err := r.list.record(kept, projectID, keyID); err != nil {
		log.Printf("WARN: sdk key %d is on the revoked list with the earlier time: %v", keyID, err)
	}
	return nil
}
