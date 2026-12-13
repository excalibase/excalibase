package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

const recordSDKKeyMadeSQL = `INSERT INTO sdk_keys_made (project_id, org_slug, key_id, created_by, root_maker) VALUES ($1, $2, $3, $4, $5) ON CONFLICT (project_id, key_id) DO NOTHING`

// RecordSDKKeyMade keeps who made an SDK key, which excalibase-auth does not, so an undo of a
// change of address can revoke it (EXC-988). It is refused once the maker's credential
// generation moved on since the request read it; the caller then revokes the key.
// Keys made before this ledger existed need no row: a change of address, and so a
// mover, did not exist before it either.
func (s *Store) RecordSDKKeyMade(ctx context.Context, made domain.SDKKeyMade) error {
	if made.ProjectID == "" || made.OrgSlug == "" || made.KeyID <= 0 || made.CreatedBy == "" {
		return errors.New("an SDK key record needs its project, organisation, key and maker")
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if err := credgen.Hold(ctx, tx, made.CreatedBy); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, recordSDKKeyMadeSQL, made.ProjectID, made.OrgSlug, made.KeyID, made.CreatedBy, credgen.RootMakerOf(ctx, made.CreatedBy))
		return err
	})
}

// A key an undo took stays here, pending, until excalibase-auth revokes it. A claim leases due keys to
// one sweeper for SDKKeyRevokeLease; a failure waits SDKKeyRevokeFirstBackoff, doubling up to the bound.
const (
	claimSDKKeyRevokesSQL = `UPDATE sdk_keys_made SET revoke_next_at = $3 WHERE (project_id, key_id) IN (SELECT project_id, key_id FROM sdk_keys_made WHERE revoke_pending_at IS NOT NULL AND revoke_next_at <= $1 ORDER BY revoke_next_at LIMIT $2 FOR UPDATE SKIP LOCKED) RETURNING project_id, org_slug, key_id, created_by`
	delaySDKKeyRevokeSQL  = `UPDATE sdk_keys_made SET revoke_attempts = revoke_attempts + 1, revoke_next_at = $3::timestamptz + make_interval(secs => LEAST($5::float8, $4::float8 * power(2, LEAST(revoke_attempts, 30)))) WHERE project_id = $1 AND key_id = $2 AND revoke_pending_at IS NOT NULL`
	forgetSDKKeySQL       = `DELETE FROM sdk_keys_made WHERE project_id = $1 AND key_id = $2`
)

// ClaimSDKKeyRevokes leases up to limit keys whose revoke is due.
func (s *Store) ClaimSDKKeyRevokes(ctx context.Context, now time.Time, limit int) ([]domain.SDKKeyMade, error) {
	rows, err := s.db.QueryContext(ctx, claimSDKKeyRevokesSQL, now.UTC(), limit, now.Add(domain.SDKKeyRevokeLease).UTC())
	if err != nil {
		return nil, err
	}
	return scanSDKKeys(rows)
}

// DelaySDKKeyRevoke puts off the next try of a revoke that failed at now.
func (s *Store) DelaySDKKeyRevoke(ctx context.Context, made domain.SDKKeyMade, now time.Time) error {
	_, err := s.db.ExecContext(ctx, delaySDKKeyRevokeSQL, made.ProjectID, made.KeyID, now.UTC(),
		domain.SDKKeyRevokeFirstBackoff.Seconds(), domain.SDKKeyRevokeMaxBackoff.Seconds())
	return err
}

// ForgetRevokedSDKKey drops the record of a key excalibase-auth has revoked.
func (s *Store) ForgetRevokedSDKKey(ctx context.Context, made domain.SDKKeyMade) error {
	_, err := s.db.ExecContext(ctx, forgetSDKKeySQL, made.ProjectID, made.KeyID)
	return err
}
