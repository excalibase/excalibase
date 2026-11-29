// Package creditnotice tells an org's owners and admins what the credit rules are about to do
// (EXC-866 C.6): that compute above the free allowance will pause on a date, a reminder a day
// before, that it was paused, and that it runs again once credit returns.
//
// It runs on its own loop and only reads what the enforcer (package creditzero) writes, so a mail
// that cannot be sent never blocks or delays a pause. Each event of one grace period is recorded
// once in the store, with its recipients fixed at that moment; a restart or a retry therefore never
// sends one twice. A send that began and has no recorded outcome (a crash mid-send) is never sent
// again either: a warning that may arrive twice is worse here than one that may not arrive.
package creditnotice

import (
	"context"
	"time"

	"github.com/excalibase/provisioning-poc/internal/creditzero"
)

// Event is one thing an org is told about during a grace period.
type Event string

const (
	// EventGraceStarted: credit ran out; services above the allowance pause on a date.
	EventGraceStarted Event = "grace_started"
	// EventReminder: about a day before that date.
	EventReminder Event = "reminder"
	// EventPaused: services were paused for credit.
	EventPaused Event = "paused"
	// EventResumed: credit returned and what was paused runs again.
	EventResumed Event = "resumed"
)

// ServiceRef names a service in a mail. Names belong to the org the mail goes to.
type ServiceRef struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// Details is what a mail says, fixed when the event is first recorded so a retry sends the same words.
type Details struct {
	OrgName  string       `json:"orgName"`
	PauseAt  time.Time    `json:"pauseAt"`
	Services []ServiceRef `json:"services"`
}

// Notice is one event of one grace period of one org. GraceStart is the credit_zero_orgs date the
// grace period counts from; it is what makes the key (org, event, grace start) one period's own.
type Notice struct {
	OrgID      string
	Event      Event
	GraceStart time.Time
	Details    Details
	CreatedAt  time.Time
}

// Delivery is one notice to one person.
type Delivery struct {
	Notice
	Recipient string
	// Attempts counts sends begun, this one included.
	Attempts int
}

// Audience is who an org's mails go to: its owner and admins with a verified email address, and
// the name the org goes by in them.
type Audience struct {
	OrgName    string
	Recipients []string
}

// State is the credit state the enforcer keeps; creditzero.Store satisfies it.
type State interface {
	Orgs(ctx context.Context) ([]creditzero.OrgState, error)
	Holdings(ctx context.Context, orgID string) (creditzero.Holdings, error)
	Paused(ctx context.Context, orgID string) ([]creditzero.Paused, error)
}

// Store is the sent-log. Every time in it is the database clock.
type Store interface {
	Now(ctx context.Context) (time.Time, error)
	Audience(ctx context.Context, orgID string) (Audience, error)
	// Notices lists the events already recorded for one grace period.
	Notices(ctx context.Context, orgID string, graceStart time.Time) (map[Event]Notice, error)
	// OpenPauses lists the paused events that have no resumed event yet.
	OpenPauses(ctx context.Context) ([]Notice, error)
	// Create records the event and one pending delivery per recipient, together. It reports false,
	// changing nothing, when the event is already recorded.
	Create(ctx context.Context, notice Notice, recipients []string) (bool, error)
	// GraceOn says whether the org's grace period that began at graceStart is still running.
	GraceOn(ctx context.Context, orgID string, graceStart time.Time) (bool, error)
	// ClaimDue marks up to limit due deliveries as sending and returns them.
	ClaimDue(ctx context.Context, limit int) ([]Delivery, error)
	Sent(ctx context.Context, delivery Delivery) error
	// Retry puts a failed delivery back to pending for another attempt at the given time.
	Retry(ctx context.Context, delivery Delivery, at time.Time, cause string) error
	GiveUp(ctx context.Context, delivery Delivery, cause string) error
	// Skip drops a delivery that is no longer true.
	Skip(ctx context.Context, delivery Delivery, reason string) error
	// AbandonUnknown gives up deliveries that have been sending for longer than the age with no
	// outcome (the process died mid-send), and reports how many.
	AbandonUnknown(ctx context.Context, age time.Duration) (int, error)
	// PurgeOrphans drops the rows of orgs that no longer exist.
	PurgeOrphans(ctx context.Context) error
}
