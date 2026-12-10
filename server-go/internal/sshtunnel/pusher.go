package sshtunnel

import (
	"context"

	"github.com/lib/pq"
)

// pushService looks at the sessions a change can have affected.
type pushService interface {
	Push(ctx context.Context, scope Scope) ([]string, error)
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
		p.events.Resync()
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
		p.events.Resync()
		return
	}
	p.events.Publish(ids)
}
