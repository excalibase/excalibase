package accountdelete

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/membership"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/lib/pq"
)

const (
	// The deletions the stuck list shows as past their cancel link (postgres_stuck.go): a cancel needs due_at
	// ahead or an owed link, so none of these can still be taken back. Both statements carry the same condition.
	isStuckSQL     = `SELECT EXISTS (SELECT 1 FROM abuse_suspensions s WHERE s.user_id = d.user_id) FROM account_deletions d WHERE d.user_id = $1 AND d.status = 'pending' AND d.due_at < now() - make_interval(secs => $2) AND NOT (d.requested_by = 'self' AND NOT d.delete_now AND d.link_owed)`
	lockStuckSQL   = `SELECT 1 FROM account_deletions d WHERE d.user_id = $1 AND d.status = 'pending' AND d.due_at < now() - make_interval(secs => $2) AND NOT (d.requested_by = 'self' AND NOT d.delete_now AND d.link_owed) AND d.busy_token = $3 FOR UPDATE OF d`
	handOverOrgSQL = `SELECT name, tier, owner_id FROM orgs WHERE id = $1`
	// Who targetMemberSQL takes, among the people membership says can run the org.
	handOverPeopleSQL = `SELECT u.id, u.email FROM users u WHERE u.id = ANY($1) AND u.id <> $2 AND u.active AND u.kind <> 'service' AND NOT EXISTS (SELECT 1 FROM abuse_suspensions s WHERE s.user_id = u.id)`
	// What the hand over brought back is protected from deletion once it is the new owner's, as after a cancel.
	protectHandedOverSQL = `UPDATE database_instances SET deletion_protection = true WHERE org_id = $2 AND status NOT IN ('PENDING_DELETION', 'DELETING', 'BACKUPS_PENDING_DELETE') AND project_id IN (SELECT unnest(queued_projects || scheduled_projects) FROM account_deletions WHERE user_id = $1)`
	// How the list names what a taker is now.
	shownOwner       = "owner"
	shownAdmin       = "admin"
	readTakersFailed = "read who can take the org: %w"
	// As a cancel does: also a listed project whose schedule lost its answer, found by its mark.
	heldByDeletionSQL = `(i.project_id = ANY(d.queued_projects) OR (i.project_id = ANY(d.scheduled_projects) AND ` + markedForDeletionSQL + `))`
	heldProjectsSQL   = `SELECT ARRAY(SELECT i.project_id FROM database_instances i WHERE i.org_id = $2 AND (i.project_id = ANY(d.queued_projects) OR (i.project_id = ANY(d.scheduled_projects) AND (i.status = 'PENDING_DELETION' OR (i.pause_reason = 'deletion' AND (i.status IN ('PAUSING', 'PAUSED') OR (i.no_database AND i.status = 'ACTIVE')))))) ORDER BY i.project_id), ARRAY(SELECT COALESCE(NULLIF(i.project_name, ''), i.project_id) FROM database_instances i WHERE i.org_id = $2 AND (i.project_id = ANY(d.queued_projects) OR (i.project_id = ANY(d.scheduled_projects) AND (i.status = 'PENDING_DELETION' OR (i.pause_reason = 'deletion' AND (i.status IN ('PAUSING', 'PAUSED') OR (i.no_database AND i.status = 'ACTIVE')))))) ORDER BY i.project_id), d.restore_due, d.busy_since + make_interval(secs => 2 * $3) FROM account_deletions d WHERE d.user_id = $1`
	stillScheduledSQL = `SELECT ARRAY_AGG(COALESCE(NULLIF(project_name, ''), project_id) ORDER BY project_id), MAX(deletion_due_at) FROM database_instances WHERE org_id = $1 AND status = $2`
	dropOrgProjectSQL = `UPDATE account_deletions SET queued_projects = ARRAY(SELECT p FROM unnest(queued_projects) p WHERE p NOT IN (SELECT project_id FROM database_instances WHERE org_id = $2)), scheduled_projects = ARRAY(SELECT p FROM unnest(scheduled_projects) p WHERE p NOT IN (SELECT project_id FROM database_instances WHERE org_id = $2)) WHERE user_id = $1`
)

// HandOverChoice reads, without changing anything, whether the org can be handed over and to whom.
func (s *PostgresStore) HandOverChoice(ctx context.Context, userID, orgID string) (*HandOverChoice, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin the hand over's read: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var suspended bool
	err = tx.QueryRowContext(ctx, isStuckSQL, userID, StuckAfter.Seconds()).Scan(&suspended)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrNotStuck
	case err != nil:
		return nil, fmt.Errorf("read the deletion: %w", err)
	case suspended:
		return nil, ErrOwnerSuspended
	}
	choice := &HandOverChoice{People: []HandOverTaker{}}
	var ownerID string
	err = tx.QueryRowContext(ctx, handOverOrgSQL, orgID).Scan(&choice.OrgName, &choice.Plan, &ownerID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && ownerID != userID) {
		return nil, ErrOrgNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read org: %w", err)
	}
	if err := refuseHeldOwnership(ctx, tx, userID, time.Now()); err != nil {
		return nil, err
	}
	return choice, s.readTakers(ctx, tx, orgID, userID, choice)
}

// readTakers lists the Owners first, then the Admins, each by address.
func (s *PostgresStore) readTakers(ctx context.Context, tx *sql.Tx, orgID, userID string, choice *HandOverChoice) error {
	if s.members == nil {
		return errNoMembers
	}
	runners, err := membership.Runners(ctx, s.members, orgID)
	if err != nil {
		return fmt.Errorf(readTakersFailed, err)
	}
	ids, shown := []string{}, map[string]string{}
	for _, runner := range runners {
		ids, shown[runner.UserID] = append(ids, runner.UserID), shownAdmin
		if runner.Owns {
			shown[runner.UserID] = shownOwner
		}
	}
	rows, err := tx.QueryContext(ctx, handOverPeopleSQL, pq.Array(ids), userID)
	if err != nil {
		return fmt.Errorf(readTakersFailed, err)
	}
	defer rows.Close()
	for rows.Next() {
		var taker HandOverTaker
		if err := rows.Scan(&taker.UserID, &taker.Email); err != nil {
			return fmt.Errorf(readTakersFailed, err)
		}
		taker.Role = shown[taker.UserID]
		choice.People = append(choice.People, taker)
	}
	slices.SortFunc(choice.People, func(a, b HandOverTaker) int {
		return cmp.Or(cmp.Compare(b.Role, a.Role), cmp.Compare(a.Email, b.Email))
	})
	return rows.Err()
}

// HeldProjects reads the org's projects the deletion queued, with what a cancel's restore reads to tell its own.
func (s *PostgresStore) HeldProjects(ctx context.Context, userID, orgID string) (*Held, error) {
	held := &Held{}
	var due []byte
	var before sql.NullTime
	var names []string
	err := s.db.QueryRowContext(ctx, heldProjectsSQL, userID, orgID, s.leaseSeconds()).Scan(pq.Array(&held.Queued), pq.Array(&names), &due, &before)
	if err != nil {
		return nil, fmt.Errorf("read what the deletion scheduled: %w", err)
	}
	held.Names = map[string]string{}
	for i, projectID := range held.Queued {
		held.Names[projectID] = names[i]
	}
	held.UnrecordedBefore = before.Time
	held.RestoreDue, err = decodeRestoreDue(due)
	return held, err
}

// HandOverStuck is the owner's own hand over, asked by staff under the lease on a stuck deletion.
func (s *PostgresStore) HandOverStuck(ctx context.Context, claim *SchedulingClaim, staffID, orgID, toUserID string) (*Transfer, error) {
	return s.transfer(ctx, transfer{orgID: orgID, from: claim.UserID, to: toUserID, caller: staffID, forOwner: true,
		also: func(ctx context.Context, tx *sql.Tx) error {
			return s.takeFromDeletion(ctx, tx, claim, orgID, toUserID)
		}})
}

// takeFromDeletion judges the deletion again with the org locked (the order a purge locks in), and takes the org's
// kept copies and projects off it.
func (s *PostgresStore) takeFromDeletion(ctx context.Context, tx *sql.Tx, claim *SchedulingClaim, orgID, toUserID string) error {
	var found int
	err := tx.QueryRowContext(ctx, lockStuckSQL, claim.UserID, StuckAfter.Seconds(), claim.Token).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotStuck
	}
	if err != nil {
		return fmt.Errorf("lock the deletion: %w", err)
	}
	// Read with the org locked: a change of access waits for this transaction.
	if s.members == nil {
		return errNoMembers
	}
	runs, err := membership.Runs(ctx, s.members, orgID, toUserID)
	if err != nil {
		return fmt.Errorf("read the new owner's role: %w", err)
	}
	if !runs {
		return ErrTargetNotEligible
	}
	if err := refuseStillScheduled(ctx, tx, orgID); err != nil {
		return err
	}
	// As a cancel does: copies the deletion cut to day 20 get their own date back.
	for _, query := range []string{restoreOrgKeptDatabasesSQL, restoreOrgKeptServicesSQL} {
		if _, err := tx.ExecContext(ctx, query, claim.UserID, storage.RetainedServiceBackupPeriod.Seconds(), orgID); err != nil {
			return fmt.Errorf("give the kept backups their date back: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, protectHandedOverSQL, claim.UserID, orgID); err != nil {
		return fmt.Errorf("protect the org's projects: %w", err)
	}
	if _, err := tx.ExecContext(ctx, dropOrgProjectSQL, claim.UserID, orgID); err != nil {
		return fmt.Errorf("take the org's projects off the deletion: %w", err)
	}
	return nil
}

// refuseStillScheduled reads the org's projects again with the org locked: the move would leave the deletion of
// one that is still scheduled running under the new owner.
func refuseStillScheduled(ctx context.Context, tx *sql.Tx, orgID string) error {
	still := &StillScheduledError{}
	var due sql.NullTime
	err := tx.QueryRowContext(ctx, stillScheduledSQL, orgID, string(domain.StatusPendingDeletion)).Scan(pq.Array(&still.Projects), &due)
	if err != nil {
		return fmt.Errorf("read the org's scheduled deletions: %w", err)
	}
	if len(still.Projects) == 0 {
		return nil
	}
	still.DueAt = due.Time
	return still
}
