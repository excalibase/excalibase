package postgres

import (
	"context"
	"fmt"
	"time"
)

// OverBudgetMailStore remembers, across restarts, when an org was last mailed that its plan budget
// stopped a step.
type OverBudgetMailStore struct{ store *Store }

func NewOverBudgetMailStore(store *Store) *OverBudgetMailStore {
	return &OverBudgetMailStore{store: store}
}

// Claim takes the org's turn to be mailed and says whether it was free: the last mail was longer ago
// than every, or there was none. Two callers racing for one org never both win. The database clock decides.
func (s *OverBudgetMailStore) Claim(ctx context.Context, orgID string, every time.Duration) (bool, error) {
	result, err := s.store.db.ExecContext(ctx, `
		INSERT INTO over_budget_mail_log (org_id, sent_at) VALUES ($1, now())
		ON CONFLICT (org_id) DO UPDATE SET sent_at = now()
		WHERE over_budget_mail_log.sent_at <= now() - make_interval(secs => $2)`, orgID, every.Seconds())
	if err != nil {
		return false, fmt.Errorf("claim over-budget mail for org %s: %w", orgID, err)
	}
	claimed, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("claim over-budget mail for org %s: %w", orgID, err)
	}
	return claimed == 1, nil
}

// Release gives the org's turn back after a mail that could not be sent.
func (s *OverBudgetMailStore) Release(ctx context.Context, orgID string) error {
	if _, err := s.store.db.ExecContext(ctx, `DELETE FROM over_budget_mail_log WHERE org_id = $1`, orgID); err != nil {
		return fmt.Errorf("release over-budget mail for org %s: %w", orgID, err)
	}
	return nil
}
