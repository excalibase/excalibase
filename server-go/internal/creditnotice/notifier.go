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
	// maxAttempts bounds a paused or resumed mail; a warning is retried until its pause date.
	maxAttempts = 12
	retryBase   = time.Minute
	retryMax    = time.Hour
	sendTimeout = 30 * time.Second
	// unknownAfter is how long a send may have no outcome before it is treated as lost to a crash.
	unknownAfter = 10 * time.Minute
	batchSize    = 50

	errAudience   = "org %s: find who to tell: %w"
	errListPaused = "org %s: list paused services: %w"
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
	failures = append(failures, n.announceResumes(ctx, orgs), n.fillEmpty(ctx), n.deliverDue(ctx))
	return errors.Join(failures...)
}

// announce records the warning, reminder and paused events of an org in its grace period. An org
// with nothing to pause is told once that its credit is used up; if it later has something to pause,
// that notice becomes the warning. The
// pause date is a whole grace after the warning was recorded, since the enforcer pauses only that
// long after it: an org first seen late (its owner was suspended, or this loop was down) is warned
// on the day it is seen and gets a full grace from then.
func (n *Notifier) announce(ctx context.Context, org creditzero.OrgState, now time.Time) error {
	if !org.AtZero || org.Since == nil || org.OwnerSuspended {
		return nil
	}
	since := *org.Since
	existing, err := n.store.Notices(ctx, org.OrgID, since)
	if err != nil {
		return fmt.Errorf("org %s: read the sent log: %w", org.OrgID, err)
	}
	if n.grace == 0 {
		return n.announceAtOnce(ctx, org, since, existing)
	}
	var failures []error
	start, warned := existing[EventGraceStarted]
	if !warned {
		created, err := n.recordWarning(ctx, org, EventGraceStarted, since, now.Add(n.grace))
		failures = append(failures, err)
		if created {
			start, warned = Notice{CreatedAt: now}, true
			existing[EventGraceStarted] = start
		}
	}
	if !warned {
		return errors.Join(failures...)
	}
	if start.Details.NothingToPause {
		replaced, err := n.warnOfPause(ctx, org, since, now.Add(n.grace))
		if !replaced {
			return errors.Join(append(failures, err)...)
		}
		start = Notice{CreatedAt: now}
		existing[EventGraceStarted] = start
	}
	pauseAt := start.CreatedAt.Add(n.grace)
	if now.Before(pauseAt) {
		return errors.Join(append(failures, n.remind(ctx, org, since, pauseAt, now, existing))...)
	}
	return errors.Join(append(failures, n.announcePause(ctx, org, since, pauseAt, existing))...)
}

// remind records the reminder once the last day begins. A grace of a day or less has none: its first
// mail was written inside the last day and already carries the warning.
func (n *Notifier) remind(ctx context.Context, org creditzero.OrgState, since, pauseAt, now time.Time, existing map[Event]Notice) error {
	remindAt := pauseAt.Add(-reminderLead)
	if _, done := existing[EventReminder]; done || now.Before(remindAt) || !existing[EventGraceStarted].CreatedAt.Before(remindAt) {
		return nil
	}
	_, err := n.recordWarning(ctx, org, EventReminder, since, pauseAt)
	return err
}

func (n *Notifier) recordWarning(ctx context.Context, org creditzero.OrgState, event Event, since, pauseAt time.Time) (bool, error) {
	details, ok, err := n.warning(ctx, org, pauseAt)
	if err != nil || !ok {
		return false, err
	}
	// The reminder is of a pause; with nothing to pause there is nothing to remind of.
	if event == EventReminder && len(details.Services) == 0 {
		return false, nil
	}
	details.NothingToPause = len(details.Services) == 0 && len(details.NotDeployed) == 0
	return n.record(ctx, org.OrgID, event, since, details)
}

// warning is what a warning of this org would say now; false when its plan has no allowance or its holdings are not settled.
func (n *Notifier) warning(ctx context.Context, org creditzero.OrgState, pauseAt time.Time) (Details, bool, error) {
	cpu, memory, ok := n.allowance(org.Tier)
	if !ok {
		return Details{}, false, nil
	}
	held, err := n.state.Holdings(ctx, org.OrgID)
	if err != nil {
		return Details{}, false, fmt.Errorf("org %s: read what it reserves: %w", org.OrgID, err)
	}
	if creditzero.Unsettled(held, cpu, memory) {
		return Details{}, false, nil
	}
	details := Details{PauseAt: pauseAt, Services: refs(creditzero.WouldPause(held, cpu, memory))}
	if held.CPUMilli > cpu || held.MemoryBytes > memory {
		details.NotDeployed = refs(held.NotDeployed)
	}
	return details, true, nil
}

// warnOfPause replaces the "nothing will pause" notice once there is something to pause.
func (n *Notifier) warnOfPause(ctx context.Context, org creditzero.OrgState, since, pauseAt time.Time) (bool, error) {
	details, ok, err := n.warning(ctx, org, pauseAt)
	if err != nil || !ok || len(details.Services)+len(details.NotDeployed) == 0 {
		return false, err
	}
	audience, err := n.store.Audience(ctx, org.OrgID)
	if err != nil {
		return false, fmt.Errorf(errAudience, org.OrgID, err)
	}
	details.OrgName = audience.OrgName
	replaced, err := n.store.Replace(ctx, Notice{OrgID: org.OrgID, Event: EventGraceStarted, GraceStart: since, Details: details}, audience.Recipients)
	if err != nil {
		return false, fmt.Errorf("org %s: record the pause warning: %w", org.OrgID, err)
	}
	return replaced, nil
}

// announceAtOnce is announce with no grace: what is above the allowance pauses straight away and is
// mailed as paused; an org with nothing to pause is still told its credit is used up.
func (n *Notifier) announceAtOnce(ctx context.Context, org creditzero.OrgState, since time.Time, existing map[Event]Notice) error {
	if err := n.announcePause(ctx, org, since, since, existing); err != nil {
		return err
	}
	if _, told := existing[EventGraceStarted]; told {
		return nil
	}
	rows, err := n.state.Paused(ctx, org.OrgID)
	if err != nil {
		return fmt.Errorf(errListPaused, org.OrgID, err)
	}
	details, ok, err := n.warning(ctx, org, since)
	if err != nil || !ok || len(rows)+len(details.Services) > 0 {
		return err
	}
	details.NothingToPause = len(details.NotDeployed) == 0
	_, err = n.record(ctx, org.OrgID, EventGraceStarted, since, details)
	return err
}

// announcePause records the paused mail once the pause has settled: services are paused for
// credit and none is still pausing.
func (n *Notifier) announcePause(ctx context.Context, org creditzero.OrgState, since, pauseAt time.Time, existing map[Event]Notice) error {
	if _, done := existing[EventPaused]; done {
		return nil
	}
	rows, err := n.state.Paused(ctx, org.OrgID)
	if err != nil {
		return fmt.Errorf(errListPaused, org.OrgID, err)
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
	_, err = n.record(ctx, org.OrgID, EventPaused, since, Details{PauseAt: pauseAt, Services: services})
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
			failures = append(failures, fmt.Errorf(errListPaused, pause.OrgID, err))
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
		return false, fmt.Errorf(errAudience, orgID, err)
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

// isWarning is a mail that is only worth sending before the pause.
func isWarning(event Event) bool { return event == EventGraceStarted || event == EventReminder }

// fillEmpty gives events recorded with nobody to tell their recipients once someone qualifies.
func (n *Notifier) fillEmpty(ctx context.Context) error {
	empty, err := n.store.EmptyNotices(ctx)
	if err != nil {
		return fmt.Errorf("list events with nobody to tell: %w", err)
	}
	var failures []error
	for _, notice := range empty {
		audience, err := n.store.Audience(ctx, notice.OrgID)
		if err != nil {
			failures = append(failures, fmt.Errorf(errAudience, notice.OrgID, err))
			continue
		}
		if len(audience.Recipients) == 0 {
			continue
		}
		failures = append(failures, n.store.AddRecipients(ctx, notice, audience.Recipients))
	}
	return errors.Join(failures...)
}

// deliverDue sends what is waiting, one mail at a time: each is claimed right before its send and
// its outcome is written even when the process is stopping, so a shutdown leaves nothing claimed
// and unsent. A send that fails is logged and retried with a growing wait.
func (n *Notifier) deliverDue(ctx context.Context) error {
	var failures []error
	requeued, lost, err := n.store.AbandonUnknown(ctx, unknownAfter)
	if err != nil {
		failures = append(failures, fmt.Errorf("settle sends with no outcome: %w", err))
	}
	if requeued > 0 || lost > 0 {
		log.Printf("credit notice: %d warnings had no outcome after %s and go out once more; %d other mails are not sent again", requeued, unknownAfter, lost)
	}
	for range batchSize {
		if ctx.Err() != nil {
			break
		}
		d, ok, err := n.store.ClaimNext(ctx)
		if err != nil {
			failures = append(failures, fmt.Errorf("claim a mail to send: %w", err))
			break
		}
		if !ok {
			break
		}
		failures = append(failures, n.deliver(ctx, d))
	}
	return errors.Join(failures...)
}

func (n *Notifier) deliver(ctx context.Context, d Delivery) error {
	settle := context.WithoutCancel(ctx)
	now, err := n.store.Now(settle)
	if err != nil {
		return fmt.Errorf("read the database clock: %w", err)
	}
	if reason, err := n.staleReason(settle, d, now); err != nil {
		return n.retry(settle, d, now, err)
	} else if reason != "" {
		return n.store.Skip(settle, d, reason)
	}
	if err := n.send(ctx, d); err != nil {
		log.Printf("credit notice: %s mail for org %s (attempt %d): %v", d.Event, d.OrgID, d.Attempts, err)
		return n.retry(settle, d, now, err)
	}
	if err := n.store.Sent(settle, d); err != nil {
		return fmt.Errorf("org %s: record the sent %s mail: %w", d.OrgID, d.Event, err)
	}
	return nil
}

// staleReason says why a mail must not go out any more, or "" when it should.
func (n *Notifier) staleReason(ctx context.Context, d Delivery, now time.Time) (string, error) {
	if isWarning(d.Event) && !d.Details.NothingToPause && !now.Before(d.Details.PauseAt) {
		return "the pause date has passed", nil
	}
	// The grace row outlives the balance by up to a pass of the enforcer, so the balance is read too.
	if isWarning(d.Event) {
		usedUp, err := n.store.UsedUp(ctx, d.OrgID)
		if err != nil {
			return "", fmt.Errorf("check the balance: %w", err)
		}
		if !usedUp {
			return "credit came back before this was sent", nil
		}
	}
	if d.Event != EventResumed {
		on, err := n.store.GraceOn(ctx, d.OrgID, d.GraceStart)
		if err != nil {
			return "", fmt.Errorf("check the grace period: %w", err)
		}
		if !on {
			return "the grace period ended before this was sent", nil
		}
	}
	can, err := n.store.CanReceive(ctx, d.OrgID, d.Recipient)
	if err != nil {
		return "", fmt.Errorf("check the recipient: %w", err)
	}
	if !can {
		return "the person is no longer a verified owner or admin of the org", nil
	}
	return "", nil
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
		IdempotencyKey: idempotencyKey(d),
		To:             []string{d.Recipient}, From: n.mail.From, FromName: n.mail.FromName, ReplyTo: n.mail.SupportEmail,
		Subject: subject, TextBody: body, Tags: map[string]string{"kind": "credit-" + string(d.Event)},
	})
	return err
}

// idempotencyKey names one mail to one person for one grace period, so a provider that honours it
// delivers a repeated send once.
func idempotencyKey(d Delivery) string {
	key := fmt.Sprintf("credit-notice/%s/%s/%d/%s", d.OrgID, d.Event, d.GraceStart.UnixMicro(), d.Recipient)
	// The warning that may replace it is another mail, not a repeat of this one.
	if d.Details.NothingToPause {
		key += "/nothing-to-pause"
	}
	return key
}

func (n *Notifier) retry(ctx context.Context, d Delivery, now time.Time, cause error) error {
	if !isWarning(d.Event) && d.Attempts >= maxAttempts {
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
