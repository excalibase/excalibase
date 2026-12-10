package sshtunnel

import (
	"context"
	"time"

	"github.com/lib/pq"
)

// The wait between tries to record a resync while the database is away starts
// at resyncBackoff and doubles up to resyncBackoffMax.
const (
	resyncBackoff    = 50 * time.Millisecond
	resyncBackoffMax = 2 * time.Second
)

// Reasons a resync is recorded for.
const (
	resyncListening   = "listening"
	resyncReconnected = "listener reconnected"
	resyncPushFailed  = "push failed"
)

// pushService looks at the sessions a change can have affected.
type pushService interface {
	Push(ctx context.Context, scope Scope, reason string) ([]string, error)
}

// closureLog records, in the platform database, that every poll must recheck.
type closureLog interface {
	RecordResync(ctx context.Context, reason string) error
}

// Pusher turns database notifications into recorded closures: the push
// records what it closes. Each replica
// runs one over the notifications it listens to, so a change made through any
// replica is looked at by this one; what it records any replica serves.
type Pusher struct {
	svc    pushService
	log    closureLog
	events *Events
	logf   func(format string, args ...any)
}

// NewPusher pushes through svc, records resyncs in log and wakes the polls waiting on events.
func NewPusher(svc pushService, log closureLog, events *Events, logf func(format string, args ...any)) *Pusher {
	return &Pusher{svc: svc, log: log, events: events, logf: logf}
}

// Serve listens, then records a resync, because a change made while the
// listener was still connecting was never delivered and the listener reports
// only a reconnect, not its first connection. It then handles notifications
// until ctx ends or the listener is closed. Listen waits for the database;
// closing the listener ends the wait.
func (p *Pusher) Serve(ctx context.Context, listener *pq.Listener) error {
	if err := Listen(listener); err != nil {
		return err
	}
	p.Resync(ctx, resyncListening)
	p.Run(ctx, listener.NotificationChannel())
	return nil
}

// Resync records that every poll must recheck all its tunnels. While the
// database cannot take it, it tries again until ctx ends; the periodic
// recheck covers the wait.
func (p *Pusher) Resync(ctx context.Context, reason string) {
	wait := resyncBackoff
	for {
		err := p.log.RecordResync(ctx, reason)
		if err == nil {
			return
		}
		p.logf("ssh tunnel push: resync not recorded yet, retrying: %v", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(wait*2, resyncBackoffMax)
	}
}

// Run handles notifications until the feed ends or ctx does. A nil
// notification is the listener's sign that its connection was lost and
// remade: notifications may have been missed, so a resync is recorded. So it
// is for a push that failed; the 30 s recheck is the floor under both.
func (p *Pusher) Run(ctx context.Context, feed <-chan *pq.Notification) {
	for {
		select {
		case <-ctx.Done():
			return
		case note, open := <-feed:
			if !open {
				return
			}
			p.handle(ctx, note)
		}
	}
}

func (p *Pusher) handle(ctx context.Context, note *pq.Notification) {
	if note == nil {
		p.Resync(ctx, resyncReconnected)
		return
	}
	trigger, err := ParseTrigger(note.Extra)
	if err != nil {
		p.logf("ssh tunnel push: skipped a notification: %v", err)
		return
	}
	if trigger.Kind == KindClosureAdded {
		p.events.Hint()
		return
	}
	if _, err := p.svc.Push(ctx, trigger.Scope(), string(trigger.Kind)); err != nil {
		p.logf("ssh tunnel push: %s: %v", trigger.Kind, err)
		p.Resync(ctx, resyncPushFailed)
	}
}
