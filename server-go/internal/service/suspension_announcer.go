package service

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

const (
	announceFirstRetry   = time.Second
	announceRetryCeiling = 30 * time.Second
	announceRetryWindow  = 10 * time.Minute
)

// ConfirmedPublisher sends a policy event and returns only once the bus has it.
type ConfirmedPublisher interface {
	PublishConfirmed(ctx context.Context, evt domain.PolicyChangeEvent) error
}

// SuspensionAnnouncer tells the engine and the auth service that a project's
// owner was suspended or unsuspended (EXC-845). Their caches would otherwise
// keep serving it for up to an hour. A suspension is not a hint that the TTL
// may cover, so an announcement the bus did not take is reported to the admin
// and retried in the background, with a backoff, until it is delivered.
type SuspensionAnnouncer struct {
	bus    ConfirmedPublisher
	delays []time.Duration

	closing   chan struct{}
	closeOnce sync.Once
	wg        sync.WaitGroup

	mu      sync.Mutex
	pending map[string]struct{}
}

// NewSuspensionAnnouncer retries a failed announcement after each of delays.
func NewSuspensionAnnouncer(bus ConfirmedPublisher, delays []time.Duration) *SuspensionAnnouncer {
	return &SuspensionAnnouncer{bus: bus, delays: delays, closing: make(chan struct{}), pending: map[string]struct{}{}}
}

// defaultAnnounceRetries waits 1s, doubling to a 30s ceiling, for ten minutes.
func defaultAnnounceRetries() []time.Duration {
	var delays []time.Duration
	var total time.Duration
	delay := announceFirstRetry
	for total < announceRetryWindow {
		delays = append(delays, delay)
		total += delay
		delay = min(delay*2, announceRetryCeiling)
	}
	return delays
}

// NewDefaultSuspensionAnnouncer retries for ten minutes before it gives up.
func NewDefaultSuspensionAnnouncer(bus ConfirmedPublisher) *SuspensionAnnouncer {
	return NewSuspensionAnnouncer(bus, defaultAnnounceRetries())
}

// AnnounceSuspensionChange sends the event once. When the bus does not take it
// the error is returned for the admin to see, and a background retry delivers it.
func (a *SuspensionAnnouncer) AnnounceSuspensionChange(ctx context.Context, projectID string) error {
	err := a.send(ctx, projectID)
	if err == nil {
		return nil
	}
	a.retryInBackground(projectID)
	return fmt.Errorf("not announced yet, retrying in the background: %w", err)
}

func (a *SuspensionAnnouncer) send(ctx context.Context, projectID string) error {
	return a.bus.PublishConfirmed(ctx, domain.PolicyChangeEvent{
		ProjectID: projectID, Kind: domain.SuspensionChangeKind, Op: domain.OpChangeUpdate,
	})
}

func (a *SuspensionAnnouncer) isClosing() bool {
	select {
	case <-a.closing:
		return true
	default:
		return false
	}
}

// sendUntilClosed sends with a context that Close cancels, so a send in flight
// does not outlive the announcer.
func (a *SuspensionAnnouncer) sendUntilClosed(projectID string) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-a.closing:
			cancel()
		case <-ctx.Done():
		}
	}()
	return a.send(ctx, projectID)
}

func (a *SuspensionAnnouncer) retryInBackground(projectID string) {
	a.mu.Lock()
	if _, running := a.pending[projectID]; running || a.isClosing() {
		a.mu.Unlock()
		return
	}
	a.pending[projectID] = struct{}{}
	a.wg.Add(1)
	a.mu.Unlock()
	go a.retry(projectID)
}

func (a *SuspensionAnnouncer) retry(projectID string) {
	defer a.wg.Done()
	defer func() {
		a.mu.Lock()
		delete(a.pending, projectID)
		a.mu.Unlock()
	}()
	for _, delay := range a.delays {
		select {
		case <-a.closing:
			return
		case <-time.After(delay):
		}
		if err := a.sendUntilClosed(projectID); err == nil {
			log.Printf("INFO: suspension of %s announced after a retry", projectID)
			return
		}
	}
	log.Printf("ERROR: suspension of %s could not be announced after %d retries: the engine and auth keep their cached copy until it expires", projectID, len(a.delays))
}

// Close stops the retries and waits for the one in flight.
func (a *SuspensionAnnouncer) Close() {
	a.closeOnce.Do(func() { close(a.closing) })
	a.wg.Wait()
}
