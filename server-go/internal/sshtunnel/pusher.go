package sshtunnel

import (
	"context"

	"github.com/lib/pq"
)

// pushService looks at the sessions a change can have affected.
type pushService interface {
	Push(ctx context.Context, scope Scope) ([]string, error)
	// NextEventSeq draws a number from the sequence the triggers number changes by.
	NextEventSeq(ctx context.Context) (uint64, error)
}

// Pusher turns database notifications into closures for the long-poll. Each
// replica runs one over the notifications it listens to, so a change made
// through any replica is looked at by this one.
type Pusher struct {
	svc    pushService
	events *Events
	logf   func(format string, args ...any)
}

// NewPusher pushes what svc closes to events.
func NewPusher(svc pushService, events *Events, logf func(format string, args ...any)) *Pusher {
	return &Pusher{svc: svc, events: events, logf: logf}
}

// Serve listens, then asks every poll from before the listening for a full
// recheck, because a change made while the listener was still connecting was
// never delivered and the listener reports only a reconnect, not its first
// connection. It then handles notifications until ctx ends or the listener is
// closed. Listen waits for the database; closing the listener ends the wait.
func (p *Pusher) Serve(ctx context.Context, listener *pq.Listener) error {
	if err := Listen(listener); err != nil {
		return err
	}
	p.Resync(ctx)
	p.Run(ctx, listener.NotificationChannel())
	return nil
}

// Resync tells every poll holding an earlier cursor to recheck all its tunnels.
// The new cursor is a number from the database, newer than any change; if the
// database cannot give one, the next number after this replica's own stands in.
func (p *Pusher) Resync(ctx context.Context) {
	seq, err := p.svc.NextEventSeq(ctx)
	if err != nil {
		p.logf("ssh tunnel push: no event number for a resync: %v", err)
		seq = p.events.Seq() + 1
	}
	p.events.Resync(seq)
}

// Run handles notifications until the feed ends or ctx does. A nil
// notification is the listener's sign that its connection was lost and
// remade: notifications may have been missed, so every poll is told to
// recheck. So is a push that failed; the 30 s recheck is the floor under both.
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
		p.Resync(ctx)
		return
	}
	trigger, err := ParseTrigger(note.Extra)
	if err != nil {
		p.logf("ssh tunnel push: skipped a notification: %v", err)
		return
	}
	ids, err := p.svc.Push(ctx, trigger.Scope())
	if err != nil {
		p.logf("ssh tunnel push: %s: %v", trigger.Kind, err)
		p.Resync(ctx)
		return
	}
	p.events.Publish(trigger.Seq, ids)
}
