package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/lib/pq"
)

// tokenColumns is the select list its scanner reads, in order.
// The queries spell it out as one literal; query_text_test pins them to it.
const tokenColumns = `token_hash, token_prefix, user_id, name, created_at, expires_at, last_used, scopes, project_id, permissions, key_id, secret_hash, status, policy_ref, policy_org_id, root_maker`

const (
	findTokenByHashSQL     = `SELECT token_hash, token_prefix, user_id, name, created_at, expires_at, last_used, scopes, project_id, permissions, key_id, secret_hash, status, policy_ref, policy_org_id, root_maker FROM access_tokens WHERE token_hash = $1`
	listTokensByUserSQL    = `SELECT token_hash, token_prefix, user_id, name, created_at, expires_at, last_used, scopes, project_id, permissions, key_id, secret_hash, status, policy_ref, policy_org_id, root_maker FROM access_tokens WHERE user_id = $1 AND status = 'active'`
	findTokenByKeyIDSQL    = `SELECT token_hash, token_prefix, user_id, name, created_at, expires_at, last_used, scopes, project_id, permissions, key_id, secret_hash, status, policy_ref, policy_org_id, root_maker FROM access_tokens WHERE key_id = $1`
	listTokensByProjectSQL = `SELECT token_hash, token_prefix, user_id, name, created_at, expires_at, last_used, scopes, project_id, permissions, key_id, secret_hash, status, policy_ref, policy_org_id, root_maker FROM access_tokens WHERE project_id = $1 ORDER BY created_at, token_hash`
)

// accessKeyLockSpace keeps the per-owner key count apart from other advisory locks.
const accessKeyLockSpace = 981

const (
	lockAccessKeysSQL        = `SELECT pg_advisory_xact_lock($1, hashtext($2))`
	lockTokenByKeyIDSQL      = `SELECT token_hash, token_prefix, user_id, name, created_at, expires_at, last_used, scopes, project_id, permissions, key_id, secret_hash, status, policy_ref, policy_org_id, root_maker FROM access_tokens WHERE key_id = $1 FOR UPDATE`
	revokeAccessKeySQL       = `UPDATE access_tokens SET status = 'revoked', revoked_at = COALESCE(revoked_at, $2) WHERE key_id = $1`
	shortenAccessKeySQL      = `UPDATE access_tokens SET expires_at = $2 WHERE key_id = $1 AND status = 'active' AND (expires_at IS NULL OR expires_at > $2) RETURNING expires_at`
	countActiveAccessKeysSQL = `SELECT count(*) FROM access_tokens WHERE user_id = $1 AND key_id IS NOT NULL AND status = 'active' AND (expires_at IS NULL OR expires_at > $2)`
)

// errHalfAccessKey is returned for a row with a key ID or a secret hash but not
// both; the schema leaves that rule to the code so an older release still runs.
var errHalfAccessKey = errors.New("an access key row needs both its key id and its secret hash")

func (s *Store) CreateToken(ctx context.Context, t *domain.AccessToken) error {
	if (t.KeyID == "") != (t.SecretHash == "") {
		return errHalfAccessKey
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin token create: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := insertToken(ctx, tx, t); err != nil {
		return err
	}
	return tx.Commit()
}

// insertToken stores t in tx once its owner's credential generation is still
// the one the request read.
func insertToken(ctx context.Context, tx *sql.Tx, t *domain.AccessToken) error {
	if (t.KeyID == "") != (t.SecretHash == "") {
		return errHalfAccessKey
	}
	if err := credgen.HoldMakers(ctx, tx, t.UserID); err != nil {
		return err
	}
	if err := credgen.HoldReplaced(ctx, tx); err != nil {
		return err
	}
	createdAt := time.Now().UTC()
	if t.CreatedAt != nil {
		createdAt = t.CreatedAt.UTC()
	}
	var expiresAt sql.NullTime
	if t.ExpiresAt != nil {
		expiresAt = sql.NullTime{Valid: true, Time: t.ExpiresAt.UTC()}
	}
	_, err := tx.ExecContext(ctx,
		`INSERT INTO access_tokens (token_hash, token_prefix, user_id, name, created_at, expires_at, scopes, project_id, permissions, key_id, secret_hash, hash_alg, policy_ref, policy_org_id, root_maker)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)`,
		t.TokenHash, t.TokenPrefix, t.UserID, t.Name, createdAt, expiresAt, nullString(t.Scopes), nullString(t.ProjectID), pq.Array(t.Permissions),
		nullString(t.KeyID), nullString(t.SecretHash), nullString(hashAlgOf(t)), nullString(t.PolicyRef), nullString(t.PolicyOrgID), nullString(credgen.MakerOf(ctx, t.UserID)))
	if isKeyPolicyViolation(err) {
		return storage.ErrPolicyNotFound
	}
	return err
}

// CreateAccessKeyCapped inserts the key only while its owner holds fewer than
// maxActive active keys. The count and the insert run under one per-owner
// lock, so parallel creates cannot all take the last slot.
func (s *Store) CreateAccessKeyCapped(ctx context.Context, t *domain.AccessToken, maxActive int) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin access key create: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, lockAccessKeysSQL, accessKeyLockSpace, t.UserID); err != nil {
		return fmt.Errorf("lock the owner's access key count: %w", err)
	}
	var active int
	if err := tx.QueryRowContext(ctx, countActiveAccessKeysSQL, t.UserID, time.Now().UTC()).Scan(&active); err != nil {
		return fmt.Errorf("count access keys: %w", err)
	}
	if active >= maxActive {
		return storage.ErrAccessKeyLimit
	}
	if err := insertToken(ctx, tx, t); err != nil {
		return err
	}
	return tx.Commit()
}

// RotateAccessKey stores fresh and retires the old key in one transaction,
// under the owner's key lock, so rotations cannot get past the cap by racing.
func (s *Store) RotateAccessKey(ctx context.Context, oldKeyID string, fresh *domain.AccessToken, grace time.Duration, maxActive int) (*time.Time, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin access key rotation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, lockAccessKeysSQL, accessKeyLockSpace, fresh.UserID); err != nil {
		return nil, fmt.Errorf("lock the owner's access key count: %w", err)
	}
	// The accounts that act for the owner are held before the membership lock, as the undo of one of them
	// write-locks its row and then takes that lock; the owner's row follows it, as a member leaving does.
	if err := credgen.HoldCallers(ctx, tx, fresh.UserID); err != nil {
		return nil, err
	}
	if err := lockKeyPolicyMember(ctx, tx, fresh); err != nil {
		return nil, err
	}
	if err := holdKeyOwner(ctx, tx, fresh.UserID); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	old, err := scanPgToken(tx.QueryRowContext(ctx, lockTokenByKeyIDSQL, oldKeyID))
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (old.UserID != fresh.UserID || !old.CountsAgainstKeyCap(now))) {
		return nil, storage.ErrAccessKeyNotRotatable
	}
	if err != nil {
		return nil, fmt.Errorf("read the key to rotate: %w", err)
	}
	if old.EndsWithinGrace(now) {
		return nil, storage.ErrAccessKeyEnding
	}
	until, err := retireInTx(ctx, tx, old, grace, maxActive, now)
	if err != nil {
		return nil, err
	}
	// The new key answers to whoever made the old one, unless the request has a maker of its own: the
	// person whose token it signed in with, or another admin rotating it.
	if err := insertToken(credgen.WithMadeByIfUnset(ctx, fresh.UserID, old.RootMaker), tx, fresh); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit access key rotation: %w", err)
	}
	return until, nil
}

// holdKeyOwner takes the owner's user row before any key row is locked. A user delete
// and an undo of a change of address lock the user row and then its keys;
// taking the same order here keeps them from waiting on each other. The accounts
// that act for the owner are held by the caller, before the membership lock.
func holdKeyOwner(ctx context.Context, tx *sql.Tx, userID string) error {
	var gone bool
	if err := tx.QueryRowContext(ctx, `SELECT NOT EXISTS (SELECT 1 FROM users WHERE id = $1)`, userID).Scan(&gone); err != nil {
		return fmt.Errorf("find the key owner: %w", err)
	}
	if gone {
		return storage.ErrAccessKeyNotRotatable
	}
	return credgen.Hold(ctx, tx, userID)
}

// retireInTx ends the old key now, or after the grace window when the owner
// has room for one more key. It returns when the old key now ends.
func retireInTx(ctx context.Context, tx *sql.Tx, old *domain.AccessToken, grace time.Duration, maxActive int, now time.Time) (*time.Time, error) {
	if grace <= 0 {
		_, err := tx.ExecContext(ctx, revokeAccessKeySQL, old.KeyID, now)
		return nil, err
	}
	var active int
	if err := tx.QueryRowContext(ctx, countActiveAccessKeysSQL, old.UserID, now).Scan(&active); err != nil {
		return nil, fmt.Errorf("count access keys: %w", err)
	}
	if active > maxActive {
		return nil, storage.ErrAccessKeyLimit
	}
	until := now.Add(grace)
	_, err := tx.ExecContext(ctx, `UPDATE access_tokens SET expires_at = $2 WHERE token_hash = $1`, old.TokenHash, until)
	return &until, err
}

func (s *Store) FindByTokenHash(ctx context.Context, hash string) (*domain.AccessToken, error) {
	row := s.db.QueryRowContext(ctx, findTokenByHashSQL, hash)
	t, err := scanPgToken(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return t, nil
}

// FindByAccessKeyID returns the access key with that public ID, revoked or not
// (the caller refuses a revoked one), or nil.
func (s *Store) FindByAccessKeyID(ctx context.Context, keyID string) (*domain.AccessToken, error) {
	t, err := scanPgToken(s.db.QueryRowContext(ctx, findTokenByKeyIDSQL, keyID))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return t, nil
}

// RevokeAccessKey marks the key revoked and keeps the row, so audit and
// last_used still say which key it was. Revoking twice is not an error.
func (s *Store) RevokeAccessKey(ctx context.Context, keyID string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, revokeAccessKeySQL, keyID, at.UTC())
	return err
}

// hashAlgOf names the scheme behind SecretHash; legacy tokens have none.
func hashAlgOf(t *domain.AccessToken) string {
	if t.SecretHash == "" {
		return ""
	}
	return auth.AccessKeyHashAlg
}

func (s *Store) ListTokensByUser(ctx context.Context, userID string) ([]*domain.AccessToken, error) {
	return s.listTokens(ctx, listTokensByUserSQL, userID)
}

// ListTokensByProject is every token bound to projectID, whoever owns it.
func (s *Store) ListTokensByProject(ctx context.Context, projectID string) ([]*domain.AccessToken, error) {
	return s.listTokens(ctx, listTokensByProjectSQL, projectID)
}

func (s *Store) listTokens(ctx context.Context, query, arg string) ([]*domain.AccessToken, error) {
	rows, err := s.db.QueryContext(ctx, query, arg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result := make([]*domain.AccessToken, 0)
	for rows.Next() {
		t, err := scanPgToken(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate rows: %w", err)
	}
	return result, nil
}

func (s *Store) DeleteToken(ctx context.Context, tokenHash string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM access_tokens WHERE token_hash = $1`, tokenHash)
	return err
}

func (s *Store) UpdateTokenExpiry(ctx context.Context, tokenHash string, expiresAt *time.Time) error {
	var value sql.NullTime
	if expiresAt != nil {
		value = sql.NullTime{Valid: true, Time: expiresAt.UTC()}
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE access_tokens SET expires_at = $2 WHERE token_hash = $1`, tokenHash, value)
	return err
}

// ShortenAccessKey moves an active key's end to until when that is sooner than its own, in one statement: a
// rotation or another shortening running at the same time waits for the row and then re-reads this condition,
// so the key never ends later than any caller asked. A key already ending sooner is returned unchanged.
func (s *Store) ShortenAccessKey(ctx context.Context, keyID string, until time.Time) (*time.Time, bool, error) {
	var expiresAt sql.NullTime
	err := s.db.QueryRowContext(ctx, shortenAccessKeySQL, keyID, until.UTC()).Scan(&expiresAt)
	if err == nil {
		return &expiresAt.Time, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, false, fmt.Errorf("shorten the access key: %w", err)
	}
	var status string
	err = s.db.QueryRowContext(ctx, `SELECT status, expires_at FROM access_tokens WHERE key_id = $1`, keyID).Scan(&status, &expiresAt)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && status != domain.TokenStatusActive) {
		return nil, false, storage.ErrAccessKeyGone
	}
	if err != nil {
		return nil, false, fmt.Errorf("read the access key: %w", err)
	}
	if !expiresAt.Valid {
		return nil, false, nil
	}
	return &expiresAt.Time, false, nil
}

func (s *Store) TouchTokenLastUsed(ctx context.Context, tokenHash string, at time.Time) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE access_tokens SET last_used = $2 WHERE token_hash = $1`, tokenHash, at.UTC())
	return err
}

type pgRowScanner interface {
	Scan(dest ...interface{}) error
}

// nullString maps "" to SQL NULL so optional text columns stay NULL rather
// than empty strings.
func nullString(v string) sql.NullString {
	return sql.NullString{Valid: v != "", String: v}
}

func scanPgToken(r pgRowScanner) (*domain.AccessToken, error) {
	var t domain.AccessToken
	var createdAt, expiresAt, lastUsed sql.NullTime
	var scopes, projectID, keyID, secretHash, status, policyRef, policyOrgID, rootMaker sql.NullString
	var permissions pq.StringArray
	if err := r.Scan(&t.TokenHash, &t.TokenPrefix, &t.UserID, &t.Name, &createdAt, &expiresAt, &lastUsed, &scopes, &projectID, &permissions, &keyID, &secretHash, &status, &policyRef, &policyOrgID, &rootMaker); err != nil {
		return nil, err
	}
	if createdAt.Valid {
		ts := createdAt.Time
		t.CreatedAt = &ts
	}
	if expiresAt.Valid {
		ts := expiresAt.Time
		t.ExpiresAt = &ts
	}
	if lastUsed.Valid {
		ts := lastUsed.Time
		t.LastUsed = &ts
	}
	t.Scopes = scopes.String
	t.ProjectID = projectID.String
	t.KeyID, t.SecretHash, t.Status, t.PolicyRef, t.PolicyOrgID, t.RootMaker = keyID.String, secretHash.String, status.String, policyRef.String, policyOrgID.String, rootMaker.String
	if len(permissions) > 0 {
		t.Permissions = []string(permissions)
	}
	return &t, nil
}
