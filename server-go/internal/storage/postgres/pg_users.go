package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/lib/pq"
)

// userColumns is the select list every user read shares, in scanUserRow order.
// The queries spell it out as one literal; query_text_test pins them to it.
const userColumns = `id, username, email, password_hash, role, active, kind, email_verified_at, created_at, updated_at, credential_generation`

// prefixedUserColumns is userColumns for a query that joins users as u.
const prefixedUserColumns = `u.id, u.username, u.email, u.password_hash, u.role, u.active, u.kind, u.email_verified_at, u.created_at, u.updated_at, u.credential_generation`

const (
	findUserByIDSQL       = `SELECT id, username, email, password_hash, role, active, kind, email_verified_at, created_at, updated_at, credential_generation FROM users WHERE id = $1`
	findUserByUsernameSQL = `SELECT id, username, email, password_hash, role, active, kind, email_verified_at, created_at, updated_at, credential_generation FROM users WHERE lower(username) = lower($1)`
	findUserByEmailSQL    = `SELECT id, username, email, password_hash, role, active, kind, email_verified_at, created_at, updated_at, credential_generation FROM users WHERE lower(email) = lower($1)
		 ORDER BY kind = 'human' DESC LIMIT 1`
	hasHumanUserSQL = `SELECT EXISTS (SELECT 1 FROM users WHERE kind <> 'service')`
	findAllUsersSQL = `SELECT id, username, email, password_hash, role, active, kind, email_verified_at, created_at, updated_at, credential_generation FROM users`
)

// CreateUser stores the account. A name or address already in use is storage.ErrUserExists: the caller
// says so in words, and never reads the driver's constraint text (EXC-1069).
func (s *Store) CreateUser(ctx context.Context, u *domain.User) error {
	now := time.Now().UTC()
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO users (id, username, email, password_hash, role, active, kind, email_verified_at, created_at, updated_at)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		u.ID, u.Username, u.Email, u.PasswordHash, u.Role, u.Active, userKind(u), u.EmailVerifiedAt, now, now)
	var pgErr *pq.Error
	if errors.As(err, &pgErr) && pgErr.Code == uniqueViolation {
		return storage.ErrUserExists
	}
	return err
}

// A new password moves the credential generation on, so what a sign-in or a
// request read before it can no longer save a session or a credential.
const (
	setUserPasswordSQL = `UPDATE users SET password_hash = $2, updated_at = $3, security_changed_at = $3, credential_generation = credential_generation + 1
		WHERE lower(username) = lower($1) RETURNING id, credential_generation`
	changeUserPasswordSQL = `UPDATE users SET password_hash = $2, updated_at = $3, security_changed_at = $3, credential_generation = credential_generation + 1
		WHERE id = $1 AND credential_generation = $4 RETURNING id, credential_generation`
)

const renewPasswordHashSQL = `UPDATE users SET password_hash = $3 WHERE id = $1 AND password_hash = $2`

// RenewPasswordHash replaces the stored hash of an unchanged password. The
// compare and the write are one statement; no row matching is not an error.
func (s *Store) RenewPasswordHash(ctx context.Context, userID, was, renewed string) error {
	_, err := s.db.ExecContext(ctx, renewPasswordHashSQL, userID, was, renewed)
	return err
}

// UpdateUserPassword sets the password and, in the same transaction, removes
// the account's no-password mark: an account that has a password is asked for it.
func (s *Store) UpdateUserPassword(ctx context.Context, username, passwordHash string) error {
	_, err := s.setPassword(ctx, setUserPasswordSQL, username, passwordHash, time.Now().UTC())
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("user %q not found", username)
	}
	return err
}

// ChangeUserPassword is UpdateUserPassword while the account is still at generation.
func (s *Store) ChangeUserPassword(ctx context.Context, userID, passwordHash string, generation int64) (int64, error) {
	next, err := s.setPassword(ctx, changeUserPasswordSQL, userID, passwordHash, time.Now().UTC(), generation)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, credgen.ErrStale
	}
	return next, err
}

func (s *Store) setPassword(ctx context.Context, update string, args ...any) (int64, error) {
	var generation int64
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var userID string
		if err := tx.QueryRowContext(ctx, update, args...).Scan(&userID, &generation); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, dropPasswordlessSQL, userID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, dropMFAChallengesSQL, userID)
		return err
	})
	return generation, err
}

func (s *Store) FindUserByID(ctx context.Context, id string) (*domain.User, error) {
	row := s.db.QueryRowContext(ctx, findUserByIDSQL, id)
	return scanUser(row)
}

func (s *Store) FindUserByUsername(ctx context.Context, username string) (*domain.User, error) {
	row := s.db.QueryRowContext(ctx, findUserByUsernameSQL, username)
	return scanUser(row)
}

// FindUserByEmail matches the address ignoring case. Human addresses are
// unique ignoring case; should a service principal share one, the human wins.
func (s *Store) FindUserByEmail(ctx context.Context, email string) (*domain.User, error) {
	row := s.db.QueryRowContext(ctx, findUserByEmailSQL, email)
	return scanUser(row)
}

func (s *Store) FindAllUsers(ctx context.Context) ([]*domain.User, error) {
	rows, err := s.db.QueryContext(ctx, findAllUsersSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result := make([]*domain.User, 0)
	for rows.Next() {
		u, err := scanUserRow(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, u)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate rows: %w", err)
	}
	return result, nil
}

func (s *Store) HasHumanUser(ctx context.Context) (bool, error) {
	var exists bool
	if err := s.db.QueryRowContext(ctx, hasHumanUserSQL).Scan(&exists); err != nil {
		return false, err
	}
	return exists, nil
}

func (s *Store) DeleteUser(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM users WHERE id = $1`, id)
	return err
}

// userKind defaults a blank kind to human so callers that predate the column
// keep creating human accounts.
func userKind(u *domain.User) string {
	if u.Kind == "" {
		return domain.UserKindHuman
	}
	return u.Kind
}

func scanUser(row *sql.Row) (*domain.User, error) {
	u, err := scanUserRow(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return u, nil
}

// scanUserRow reads one user in userColumns order.
func scanUserRow(r pgRowScanner) (*domain.User, error) {
	var u domain.User
	var kind sql.NullString
	var verifiedAt, createdAt, updatedAt sql.NullTime
	if err := r.Scan(&u.ID, &u.Username, &u.Email, &u.PasswordHash, &u.Role, &u.Active, &kind, &verifiedAt, &createdAt, &updatedAt, &u.CredentialGeneration); err != nil {
		return nil, err
	}
	u.Kind = kind.String
	if u.Kind == "" {
		u.Kind = domain.UserKindHuman
	}
	if verifiedAt.Valid {
		ts := verifiedAt.Time
		u.EmailVerifiedAt = &ts
	}
	if createdAt.Valid {
		ts := createdAt.Time
		u.CreatedAt = &ts
	}
	if updatedAt.Valid {
		ts := updatedAt.Time
		u.UpdatedAt = &ts
	}
	return &u, nil
}
