package creditnotice

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/creditzero"
	"github.com/excalibase/provisioning-poc/internal/email"
)

const (
	// reminderLead is how long before the pause the reminder goes out.
	reminderLead = 24 * time.Hour
	// maxAttempts is how many times one mail to one person is tried before it is given up.
	maxAttempts = 12
	retryBase   = time.Minute
	retryMax    = time.Hour
	sendTimeout = 30 * time.Second
	// unknownAfter is how long a send may have no outcome before it is treated as lost to a crash.
	unknownAfter = 10 * time.Minute
	batchSize    = 50
)

// Notifier sends the credit mails. Run it on the leading replica only.
type Notifier struct {
	state     State
	store     Store
	sender    email.Sender
	allowance creditzero.Allowance
	grace     time.Duration
	mail      MailConfig
}

func New(state State, store Store, sender email.Sender, allowance creditzero.Allowance, grace time.Duration, mail MailConfig) *Notifier {
	return &Notifier{state: state, store: store, sender: sender, allowance: allowance, grace: grace, mail: mail}
}

// Pass records the events that are due and sends what is waiting. A failure in one step or for one
// org is reported at the end and stops nothing else.
func (n *Notifier) Pass(ctx context.Context) error {
	now, err := n.store.Now(ctx)
	if err != nil {
		return fmt.Errorf("read the database clock: %w", err)
	}
	orgs, err := n.state.Orgs(ctx)
	if err != nil {
		return fmt.Errorf("list orgs: %w", err)
	}
	failures := []error{n.store.PurgeOrphans(ctx)}
	for _, org := range orgs {
		failures = append(failures, n.announce(ctx, org, now))
	}
	failures = append(failures, n.announceResumes(ctx, orgs), n.deliverDue(ctx, now))
	return errors.Join(failures...)
}

// announce records the warning, reminder and paused events of an org in its grace period.
func (n *Notifier) announce(ctx context.Context, org creditzero.OrgState, now time.Time) error {
	if !org.AtZero || org.Since == nil || org.OwnerSuspended {
		return nil
	}
	since := *org.Since
	existing, err := n.store.Notices(ctx, org.OrgID, since)
	if err != nil {
		return fmt.Errorf("org %s: read the sent log: %w", org.OrgID, err)
	}
	end := since.Add(n.grace)
	if !now.Before(end) {
		return n.announcePause(ctx, org, since, existing)
	}
	return n.warn(ctx, org, since, end, now, existing)
}

// warn records the grace-start mail, and the reminder once the last day begins. An org whose
// running services already fit its allowance loses nothing and is not warned.
func (n *Notifier) warn(ctx context.Context, org creditzero.OrgState, since, end, now time.Time, existing map[Event]Notice) error {
	var failures []error
	if _, done := existing[EventGraceStarted]; !done {
		created, err := n.recordWarning(ctx, org, EventGraceStarted, since, end)
		failures = append(failures, err)
		if created {
			existing[EventGraceStarted] = Notice{CreatedAt: now}
		}
	}
	remindAt := end.Add(-reminderLead)
	if now.Before(remindAt) {
		return errors.Join(failures...)
	}
	if _, done := existing[EventReminder]; done {
		return errors.Join(failures...)
	}
	// A first mail written inside the last day already carries the warning; for a grace of a day or
	// less that is always so, and no reminder follows it.
	if start, ok := existing[EventGraceStarted]; ok && !start.CreatedAt.Before(remindAt) {
		return errors.Join(failures...)
	}
	_, err := n.recordWarning(ctx, org, EventReminder, since, end)
	return errors.Join(append(failures, err)...)
}

func (n *Notifier) recordWarning(ctx context.Context, org creditzero.OrgState, event Event, since, end time.Time) (bool, error) {
	cpu, memory, ok := n.allowance(org.Tier)
	if !ok {
		return false, nil
	}
	held, err := n.state.Holdings(ctx, org.OrgID)
	if err != nil {
		return false, fmt.Errorf("org %s: read what it reserves: %w", org.OrgID, err)
	}
	services := refs(creditzero.WouldPause(held, cpu, memory))
	if len(services) == 0 {
		return false, nil
	}
	return n.record(ctx, org.OrgID, event, since, Details{PauseAt: end, Services: services})
}

// announcePause records the paused mail once the pause has settled: services are paused for
// credit and none is still pausing.
func (n *Notifier) announcePause(ctx context.Context, org creditzero.OrgState, since time.Time, existing map[Event]Notice) error {
	if _, done := existing[EventPaused]; done {
		return nil
	}
	rows, err := n.state.Paused(ctx, org.OrgID)
	if err != nil {
		return fmt.Errorf("org %s: list paused services: %w", org.OrgID, err)
	}
	var services []ServiceRef
	for _, row := range rows {
		switch row.State {
		case creditzero.HoldBusy:
			return nil
		case creditzero.HoldPaused:
			services = append(services, ServiceRef{Kind: row.Kind, Name: row.Name})
		}
	}
	if len(services) == 0 {
		return nil
	}
	_, err = n.record(ctx, org.OrgID, EventPaused, since, Details{PauseAt: since.Add(n.grace), Services: services})
	return err
}

// announceResumes records the resumed mail for every org that was told of a pause and whose paused
// services are all running again.
func (n *Notifier) announceResumes(ctx context.Context, orgs []creditzero.OrgState) error {
	open, err := n.store.OpenPauses(ctx)
	if err != nil {
		return fmt.Errorf("list pauses awaiting a resume mail: %w", err)
	}
	byID := make(map[string]creditzero.OrgState, len(orgs))
	for _, org := range orgs {
		byID[org.OrgID] = org
	}
	var failures []error
	for _, pause := range open {
		org, known := byID[pause.OrgID]
		if !known || (org.AtZero && org.Since != nil && org.Since.Equal(pause.GraceStart)) {
			continue
		}
		rows, err := n.state.Paused(ctx, pause.OrgID)
		if err != nil {
			failures = append(failures, fmt.Errorf("org %s: list paused services: %w", pause.OrgID, err))
			continue
		}
		if len(rows) > 0 {
			continue
		}
		_, err = n.record(ctx, pause.OrgID, EventResumed, pause.GraceStart, pause.Details)
		failures = append(failures, err)
	}
	return errors.Join(failures...)
}

// record writes the event with the people who will be told, once.
func (n *Notifier) record(ctx context.Context, orgID string, event Event, since time.Time, details Details) (bool, error) {
	audience, err := n.store.Audience(ctx, orgID)
	if err != nil {
		return false, fmt.Errorf("org %s: find who to tell: %w", orgID, err)
	}
	details.OrgName = audience.OrgName
	created, err := n.store.Create(ctx, Notice{OrgID: orgID, Event: event, GraceStart: since, Details: details}, audience.Recipients)
	if err != nil {
		return false, fmt.Errorf("org %s: record the %s mail: %w", orgID, event, err)
	}
	if created && len(audience.Recipients) == 0 {
		log.Printf("credit notice: org %s has no owner or admin with a verified email; the %s mail has nobody to go to", orgID, event)
	}
	return created, nil
}

func refs(services []creditzero.Service) []ServiceRef {
	out := make([]ServiceRef, len(services))
	for i, service := range services {
		out[i] = ServiceRef{Kind: service.Kind, Name: service.Name}
	}
	return out
}

// deliverDue sends what is waiting. A send that fails is logged and retried with a growing wait.
func (n *Notifier) deliverDue(ctx context.Context, now time.Time) error {
	var failures []error
	if lost, err := n.store.AbandonUnknown(ctx, unknownAfter); err != nil {
		failures = append(failures, fmt.Errorf("give up lost sends: %w", err))
	} else if lost > 0 {
		log.Printf("credit notice: %d mails had no outcome after %s (a restart mid-send); they are not sent again", lost, unknownAfter)
	}
	due, err := n.store.ClaimDue(ctx, batchSize)
	if err != nil {
		return errors.Join(append(failures, fmt.Errorf("claim mails to send: %w", err))...)
	}
	for _, delivery := range due {
		failures = append(failures, n.deliver(ctx, delivery, now))
	}
	return errors.Join(failures...)
}

func (n *Notifier) deliver(ctx context.Context, d Delivery, now time.Time) error {
	if d.Event != EventResumed {
		on, err := n.store.GraceOn(ctx, d.OrgID, d.GraceStart)
		if err != nil {
			return n.retry(ctx, d, now, fmt.Errorf("check the grace period: %w", err))
		}
		if !on {
			return n.store.Skip(ctx, d, "the grace period ended before this was sent")
		}
	}
	if err := n.send(ctx, d); err != nil {
		log.Printf("credit notice: %s mail for org %s (attempt %d of %d): %v", d.Event, d.OrgID, d.Attempts, maxAttempts, err)
		return n.retry(ctx, d, now, err)
	}
	if err := n.store.Sent(ctx, d); err != nil {
		return fmt.Errorf("org %s: record the sent %s mail: %w", d.OrgID, d.Event, err)
	}
	return nil
}

// send turns a provider panic into a failed attempt: the notifier loop must survive it.
func (n *Notifier) send(ctx context.Context, d Delivery) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("the mail sender panicked: %v", recovered)
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	subject, body := Render(d, n.mail)
	_, err = n.sender.Send(ctx, email.Message{
		To: []string{d.Recipient}, From: n.mail.From, FromName: n.mail.FromName, ReplyTo: n.mail.SupportEmail,
		Subject: subject, TextBody: body, Tags: map[string]string{"kind": "credit-" + string(d.Event)},
	})
	return err
}

func (n *Notifier) retry(ctx context.Context, d Delivery, now time.Time, cause error) error {
	if d.Attempts >= maxAttempts {
		log.Printf("credit notice: giving up the %s mail for org %s after %d attempts: %v", d.Event, d.OrgID, d.Attempts, cause)
		return n.store.GiveUp(ctx, d, cause.Error())
	}
	return n.store.Retry(ctx, d, now.Add(backoff(d.Attempts)), cause.Error())
}

// backoff is 1 minute after the first failure, doubling up to 1 hour.
func backoff(attempts int) time.Duration {
	wait := retryBase << (attempts - 1)
	if wait > retryMax || wait <= 0 {
		return retryMax
	}
	return wait
}

// Leader says whether this replica is the one that sends.
type Leader interface {
	IsLeader(ctx context.Context) (bool, error)
}

// Tick is one round on the leading replica. Its failures are logged, never returned: nothing the
// notifier does reaches the enforcer.
func (n *Notifier) Tick(ctx context.Context, leader Leader) {
	leading, err := leader.IsLeader(ctx)
	if err != nil {
		log.Printf("credit notice: leadership check: %v", err)
		return
	}
	if !leading {
		return
	}
	if err := n.Pass(ctx); err != nil {
		log.Printf("credit notice: %v", err)
	}
}

// Start runs Tick every interval and returns the function that stops it.
func (n *Notifier) Start(ctx context.Context, leader Leader, every time.Duration) func() {
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			n.Tick(ctx, leader)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return cancel
}
