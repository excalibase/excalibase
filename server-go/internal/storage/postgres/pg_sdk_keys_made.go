package postgres

import (
	"context"
	"database/sql"
	"errors"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

const recordSDKKeyMadeSQL = `INSERT INTO sdk_keys_made (project_id, org_slug, key_id, created_by) VALUES ($1, $2, $3, $4) ON CONFLICT (project_id, key_id) DO NOTHING`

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
		_, err := tx.ExecContext(ctx, recordSDKKeyMadeSQL, made.ProjectID, made.OrgSlug, made.KeyID, made.CreatedBy)
		return err
	})
}
