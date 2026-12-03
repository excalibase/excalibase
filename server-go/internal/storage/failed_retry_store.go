package storage

import (
	"context"
	"time"
)

// RetryAttemptStore keeps, durably, when each retry of a failed project began
// to build (EXC-762). The cap on attempts lives here and not in memory, so a
// restart or a second replica does not reset it.
type RetryAttemptStore interface {
	// RetryAttemptsSince lists the attempts of the project at or after since,
	// newest first.
	RetryAttemptsSince(ctx context.Context, projectID string, since time.Time) ([]time.Time, error)
	// RecordRetryAttempt files an attempt made at the given time.
	RecordRetryAttempt(ctx context.Context, projectID string, at time.Time) error
}

// ProjectAuditEntry is one customer action on a project. It carries plain
// words only: no failure text, no namespace, no secret.
type ProjectAuditEntry struct {
	ProjectID   string
	OrgID       string
	ActorUserID string
	Action      string
	// Outcome is empty for a request and names how a finished action ended.
	Outcome string
	// DetailKind is the plain class of the failure the action concerned.
	DetailKind string
	At         time.Time
}

// ProjectAuditStore appends the customer actions on a project. Entries are
// never changed.
type ProjectAuditStore interface {
	AppendProjectAudit(ctx context.Context, entry ProjectAuditEntry) error
	// ProjectAudit lists a project's entries, oldest first.
	ProjectAudit(ctx context.Context, projectID string) ([]ProjectAuditEntry, error)
}
