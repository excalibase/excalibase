package behaviour

import (
	"errors"
	"time"
)

// ErrReviewNotOpen is a dismissal of a review that is unknown or already closed.
var ErrReviewNotOpen = errors.New("no open review with that id")

// Review statuses.
const (
	StatusOpen      = "open"
	StatusDismissed = "dismissed"
	StatusActioned  = "actioned"
)

// LevelReview is the only level a finding has today: every signal built so far
// is in the volume family, and a higher level needs two families, one of them
// relay coupling or edge shape (plan section 3.1). The field exists so the
// column can show a level when those signals land.
const LevelReview = "review"

// Rules are how repeated findings and dismissals behave.
type Rules struct {
	MuteDays     int
	GrowthFactor float64
}

// Outcome says what recording a finding did.
type Outcome string

const (
	OutcomeOpened     Outcome = "opened"
	OutcomeUpdated    Outcome = "updated"
	OutcomeSuppressed Outcome = "suppressed"
)

// Review is one stored finding: what a person looks at.
type Review struct {
	ID int64
	Subject
	// OwnerEmail is the owner's address now, read at list time; empty once the account is gone.
	OwnerEmail string
	Signal     string
	Status     string
	FirstSeen  time.Time
	LastSeen   time.Time
	// Peak is the largest magnitude seen while the review was open.
	Peak     float64
	Evidence map[string]float64

	// TriageNote is a reader's note on the review; nil until one writes it.
	TriageNote *string

	DismissedAt   *time.Time
	DismissedBy   string
	DismissedPeak float64
	MuteUntil     *time.Time
}

// AppVolume is one app's bytes over the last 24 hours and 30 days.
type AppVolume struct {
	ProjectID, AppID string
	// OwnerID and Tier are the snapshot taken with the traffic; empty when it predates the snapshot.
	OwnerID, Tier string
	Totals
}

// Review event actions: the audit trail of what happened to a review.
const (
	EventOpened    = "opened"
	EventDismissed = "dismissed"
)

// ReviewEvent is one row of a review's append-only audit trail.
type ReviewEvent struct {
	ID       int64
	ReviewID int64
	At       time.Time
	Actor    string
	Action   string
	Note     string
	// Evidence is the review's numbers when the event happened.
	Evidence map[string]float64
}

// Dismissal asks to close open reviews. Its audit rows are written with the
// reviews, so the audit is as all-or-nothing as the dismissal.
type Dismissal struct {
	IDs      []int64
	Actor    string
	ActorIP  string
	Reason   string
	Now      time.Time
	MuteDays int
}

const (
	// AuditActionDismiss and AuditResourceReview name a dismissal in the audit log.
	AuditActionDismiss  = "behaviour.review.dismiss"
	AuditResourceReview = "abuse_review"
)
