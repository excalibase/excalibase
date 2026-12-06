package postgres

import "context"

// MarkStudioPasswordless records that the account holds no password anyone
// knows (a provider sign-in made it, or its password was discarded). Call it
// after the unusable hash is stored: setting any password removes the mark.
func (s *Store) MarkStudioPasswordless(ctx context.Context, userID string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO studio_passwordless_users (user_id) VALUES ($1) ON CONFLICT (user_id) DO NOTHING`, userID)
	return err
}

// StudioPasswordless reports whether the account is marked as having no password.
func (s *Store) StudioPasswordless(ctx context.Context, userID string) (bool, error) {
	var marked bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM studio_passwordless_users WHERE user_id = $1)`, userID).Scan(&marked)
	return marked, err
}
