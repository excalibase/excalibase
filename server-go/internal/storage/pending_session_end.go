package storage

import (
	"context"
	"slices"
	"time"
)

// PendingSessionEnd is the old sessions a password reset has still to end on one
// database copy that was not ready when the passwords changed (bug 58). The copy
// must first replay past Position, the primary's write position after the
// change, and then ends every session of the Roles: until then it took the old password. ResetAt, the
// primary's clock after the last password changed, tells a later reset's row from this one.
type PendingSessionEnd struct {
	ProjectID string
	Pod       string
	Roles     []string
	Position  string
	ResetAt   time.Time
}

// PendingSessionEndStore keeps that work durably, one row per project and copy, so a restart
// of provisioning loses none of it and two provisioning pods read the same rows.
type PendingSessionEndStore interface {
	// SavePendingSessionEnd records a copy's work; a row already there is merged with
	// MergePendingSessionEnd, so a second reset meanwhile never loses roles or moves the cutoff back.
	SavePendingSessionEnd(ctx context.Context, row PendingSessionEnd) error
	PendingSessionEnds(ctx context.Context, projectID string) ([]PendingSessionEnd, error)
	ProjectsWithPendingSessionEnds(ctx context.Context) ([]string, error)
	// ClearPendingSessionEnd removes the copy's row only if no reset newer than resetAt replaced it.
	ClearPendingSessionEnd(ctx context.Context, projectID, pod string, resetAt time.Time) error
}

// MergePendingSessionEnd combines a stored row with a newer write: the roles of both, and the
// position and cutoff of the later reset.
func MergePendingSessionEnd(stored, written PendingSessionEnd) PendingSessionEnd {
	if stored.ProjectID == "" {
		return written
	}
	merged := stored
	if written.ResetAt.After(stored.ResetAt) {
		merged.Position, merged.ResetAt = written.Position, written.ResetAt
	}
	merged.Roles = slices.Clone(stored.Roles)
	for _, role := range written.Roles {
		if !slices.Contains(merged.Roles, role) {
			merged.Roles = append(merged.Roles, role)
		}
	}
	slices.Sort(merged.Roles)
	return merged
}
