package postgres

import (
	"context"
	"fmt"
	"time"
)

// autoBannedSinceSQL reads the audit log for a placed automatic ban of one
// address at one database. The needle is the quoted address inside the details
// the detector wrote, so a longer address never matches a shorter one.
const autoBannedSinceSQL = `SELECT EXISTS (
	SELECT 1 FROM audit_log
	WHERE project_id = $1 AND action = 'db_endpoint.ban.auto' AND timestamp > $2 AND position($3 in details) > 0)`

// AutoBannedSince says whether the detector placed a ban of cidr at the project
// after since. The audit log outlives a restart, which an in-process memory does not.
func (s *Store) AutoBannedSince(ctx context.Context, projectID, cidr string, since time.Time) (bool, error) {
	var found bool
	needle := `"cidr":"` + cidr + `"`
	if err := s.db.QueryRowContext(ctx, autoBannedSinceSQL, projectID, since, needle).Scan(&found); err != nil {
		return false, fmt.Errorf("automatic ban history: %w", err)
	}
	return found, nil
}
