package accountdelete

import (
	"context"
	"log"
)

// AuditHeldExpired records that a held deletion reached the deadline and goes on by itself.
const AuditHeldExpired = "studio_account.delete_hold_expired"

// expireHolds turns a deletion still held PersonalDataDeadline after the request, by a suspension or for want of
// its new cancel link, into a delete-now: the account, its projects and their backups go, suspended or not
// (owner decision 2026-12-24, EXC-1134).
func (s *Service) expireHolds(ctx context.Context, report *Report) {
	expired, err := s.deps.Store.ExpireHolds(ctx, PersonalDataDeadline)
	if err != nil {
		log.Printf("account deletion sweep: end the holds past the deadline: %v", err)
		report.Failed += failures(err)
	}
	for _, userID := range expired {
		s.audit(ctx, AuditHeldExpired, "", userID, nil)
	}
}

// failures counts the errors joined into one.
func failures(err error) int {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		return len(joined.Unwrap())
	}
	return 1
}
