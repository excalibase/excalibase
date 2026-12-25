package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// confirmMailLockKey serialises the count and insert across projects and
// server copies, since the platform's limit is shared by all of them.
const (
	confirmMailLockKey = 0
	confirmMailLock    = `SELECT pg_advisory_xact_lock($1, $2)`
)

// TakeConfirmMail records one verification or password-reset mail when the
// project, its organisation and the platform have room left in the last day.
// Past the platform's limit a project still gets limits.Floor of them.
func (s *Store) TakeConfirmMail(ctx context.Context, projectID string, limits domain.ConfirmMailLimits) (domain.ConfirmMailTake, error) {
	var take domain.ConfirmMailTake
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return take, fmt.Errorf("begin confirm mail: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, confirmMailLock, signInMailLockSpace, confirmMailLockKey); err != nil {
		return take, fmt.Errorf("lock confirm mail budget: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM confirm_mail_sends WHERE sent_at < clock_timestamp() - INTERVAL '1 day'`); err != nil {
		return take, fmt.Errorf("prune confirm mail: %w", err)
	}
	var orgID string
	err = tx.QueryRowContext(ctx, `SELECT org_id FROM database_instances WHERE project_id = $1`, projectID).Scan(&orgID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return take, fmt.Errorf("read confirm mail organisation: %w", err)
	}
	var orgUsed int
	if err := tx.QueryRowContext(ctx,
		`SELECT count(*) FILTER (WHERE project_id = $1),
		        count(*) FILTER (WHERE org_id = $2 AND org_id <> '' AND paid = $3),
		        count(*)
		 FROM confirm_mail_sends WHERE kind = $4`, projectID, orgID, limits.Paid, limits.Kind).
		Scan(&take.Used, &orgUsed, &take.PlatformUsed); err != nil {
		return take, fmt.Errorf("count confirm mail: %w", err)
	}
	take.PlatformSpent = take.PlatformUsed >= limits.Platform
	take.OrgSpent = orgUsed >= limits.PerOrg
	if take.Used >= limits.PerProject || take.OrgSpent || (take.PlatformSpent && take.Used >= limits.Floor) {
		// The project's own limits are the answer where they are what refused it.
		take.PlatformSpent = take.PlatformSpent && take.Used < limits.PerProject && !take.OrgSpent
		return take, nil
	}
	if err := tx.QueryRowContext(ctx,
		`INSERT INTO confirm_mail_sends (project_id, org_id, kind, paid) VALUES ($1, $2, $3, $4) RETURNING id`,
		projectID, orgID, limits.Kind, limits.Paid).Scan(&take.ID); err != nil {
		return take, fmt.Errorf("record confirm mail: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return take, fmt.Errorf("commit confirm mail: %w", err)
	}
	take.Taken = true
	take.Used++
	take.PlatformUsed++
	return take, nil
}

// ReturnConfirmMail gives back the place of a mail that was not sent.
func (s *Store) ReturnConfirmMail(ctx context.Context, id int64) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM confirm_mail_sends WHERE id = $1`, id); err != nil {
		return fmt.Errorf("return confirm mail: %w", err)
	}
	return nil
}
