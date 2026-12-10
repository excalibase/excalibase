package sshtunnel

import (
	"context"
	"time"

	"github.com/lib/pq"
)

// The wait between draws of a number while the database cannot hand one out
// starts at drawBackoff and doubles up to drawBackoffMax.
const (
	drawBackoff    = 50 * time.Millisecond
	drawBackoffMax = 2 * time.Second
)

// pushService looks at the sessions a change can have affected.
type pushService interface {
	Push(ctx context.Context, scope Scope) ([]string, error)
	// NextEventSeq draws a number from the sequence the triggers number changes
	// by and announces it to every replica.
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
// The new cursor is a number the database drew and announced, newer than any
// change. It is never made up: a made-up number can later be drawn for a real
// change, which a poll holding it would then skip. While the database cannot
// answer, the resync waits; the periodic recheck covers the wait.
func (p *Pusher) Resync(ctx context.Context) {
	if seq, ok := p.draw(ctx); ok {
		p.events.Resync(seq)
	}
}

// draw asks the database for a fresh number until it answers or ctx ends.
func (p *Pusher) draw(ctx context.Context) (uint64, bool) {
	wait := drawBackoff
	for {
		seq, err := p.svc.NextEventSeq(ctx)
		if err == nil {
			return seq, true
		}
		p.logf("ssh tunnel push: no event number yet, retrying: %v", err)
		select {
		case <-ctx.Done():
			return 0, false
		case <-time.After(wait):
		}
		wait = min(wait*2, drawBackoffMax)
	}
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
	if trigger.Kind == KindNumberDrawn {
		p.events.Publish(trigger.Seq, nil)
		return
	}
	ids, err := p.svc.Push(ctx, trigger.Scope())
	if err != nil {
		p.logf("ssh tunnel push: %s: %v", trigger.Kind, err)
		p.Resync(ctx)
		return
	}
	late := trigger.Seq <= p.events.Seq()
	p.events.Publish(trigger.Seq, ids)
	if late && len(ids) > 0 {
		// Numbers are drawn before commit and notices arrive in commit order, so a change numbered at
		// or below one already handled can be behind a poll's cursor: send it again under a fresh number.
		p.republish(ctx, ids)
	}
}

// republish sends closures again under a number newer than every cursor out.
func (p *Pusher) republish(ctx context.Context, ids []string) {
	if seq, ok := p.draw(ctx); ok {
		p.events.Publish(seq, ids)
	}
}
