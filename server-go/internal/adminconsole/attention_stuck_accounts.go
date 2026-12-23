package adminconsole

import (
	"context"
	"fmt"
	"time"
)

// StuckBlockerBrief is one thing that keeps a due account deletion from finishing, as an admin reads it.
type StuckBlockerBrief struct {
	// Kind is "project", "container" or "shared_org".
	Kind        string `json:"kind"`
	ProjectID   string `json:"projectId,omitempty"`
	ProjectName string `json:"projectName,omitempty"`
	OrgID       string `json:"orgId"`
	OrgName     string `json:"orgName"`
	Status      string `json:"status,omitempty"`
	Reason      string `json:"reason"`
}

// StuckAccountBrief is an account deletion more than a day past due (EXC-1127).
type StuckAccountBrief struct {
	UserID    string `json:"userId"`
	Email     string `json:"email"`
	DeleteNow bool   `json:"deleteNow"`
	// RequestedAt, DueAt and DeadlineAt: when it was asked, was due, and the 20 days since the request end.
	RequestedAt time.Time `json:"requestedAt"`
	DueAt       time.Time `json:"dueAt"`
	DeadlineAt  time.Time `json:"deadlineAt"`
	// Phase is "stuck", "deadline_near" (18 days) or "deadline_passed" (20 days).
	Phase    string `json:"phase"`
	DaysLeft int    `json:"daysLeft"`
	// HolderNotified says the holder of a delete-now was mailed that it takes longer.
	HolderNotified bool                `json:"holderNotified"`
	Blockers       []StuckBlockerBrief `json:"blockers"`
}

// StuckAccountSource lists the stuck account deletions, oldest due first. The list is short: an alert is raised
// for each one.
type StuckAccountSource interface {
	StuckAccountDeletions(ctx context.Context) ([]StuckAccountBrief, error)
}

// WithStuckAccounts adds the list of stuck account deletions to the card.
func (a *Attention) WithStuckAccounts(source StuckAccountSource) *Attention {
	a.stuckAccounts = source
	return a
}

// HasStuckAccounts says the list is wired.
func (a *Attention) HasStuckAccounts() bool { return a.stuckAccounts != nil }

// StuckAccounts pages the account deletions more than a day past due, oldest due first. The source answers the
// whole short list, so the cursor is the (due date, user id) of the last row: a deletion that finishes between
// two pages cannot move the next one.
func (a *Attention) StuckAccounts(ctx context.Context, token string, limit int) (CursorPage[StuckAccountBrief], error) {
	query, err := a.query(token, limit)
	if err != nil {
		return CursorPage[StuckAccountBrief]{}, err
	}
	all, err := a.stuckAccounts.StuckAccountDeletions(ctx)
	if err != nil {
		return CursorPage[StuckAccountBrief]{}, fmt.Errorf("list stuck account deletions: %w", err)
	}
	page := CursorPage[StuckAccountBrief]{Items: []StuckAccountBrief{}, Total: len(all)}
	for _, item := range all {
		if query.After != nil && !afterCursor(item, *query.After) {
			continue
		}
		if len(page.Items) == query.Limit {
			last := page.Items[len(page.Items)-1]
			page.NextCursor = EncodeCursor(Cursor{At: &last.DueAt, ID: last.UserID})
			break
		}
		page.Items = append(page.Items, item)
	}
	return page, nil
}

// afterCursor says the row sorts after the cursor's: later due, or the same due and a larger id.
func afterCursor(item StuckAccountBrief, cursor Cursor) bool {
	if cursor.At == nil {
		return item.UserID > cursor.ID
	}
	if item.DueAt.Equal(*cursor.At) {
		return item.UserID > cursor.ID
	}
	return item.DueAt.After(*cursor.At)
}
