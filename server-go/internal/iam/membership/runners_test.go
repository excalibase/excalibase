package membership

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

type orgRows struct {
	roles   map[string]string
	listErr error
	getErr  error
}

func (o orgRows) ListOrgMembers(context.Context, string) ([]*domain.OrgMember, error) {
	rows := []*domain.OrgMember{}
	for _, id := range []string{"viewer", "developer", "admin", "owner", "gone"} {
		rows = append(rows, &domain.OrgMember{UserID: id})
	}
	return rows, o.listErr
}

func (o orgRows) GetOrgMember(_ context.Context, _, userID string) (*domain.OrgMember, error) {
	role, ok := o.roles[userID]
	if !ok {
		return nil, fmt.Errorf("org member not found: %w", sql.ErrNoRows)
	}
	return &domain.OrgMember{UserID: userID, Role: role}, o.getErr
}

func TestRunnersAreTheAdminsAndOwners(t *testing.T) {
	src := orgRows{roles: map[string]string{"viewer": "viewer", "developer": "developer", "admin": "admin", "owner": "owner"}}
	runners, err := Runners(t.Context(), src, "o")
	if err != nil || len(runners) != 2 || runners[0] != (Runner{UserID: "admin"}) || runners[1] != (Runner{UserID: "owner", Owns: true}) {
		t.Fatalf("%+v %v", runners, err)
	}
	for userID, want := range map[string]bool{"viewer": false, "developer": false, "admin": true, "owner": true, "gone": false} {
		if runs, err := Runs(t.Context(), src, "o", userID); err != nil || runs != want {
			t.Errorf("%s: %v %v", userID, runs, err)
		}
	}
}

func TestRunnersNeverAnswerAShorterListForAReadThatFailed(t *testing.T) {
	boom := errors.New("database down")
	for name, src := range map[string]orgRows{
		"the list": {listErr: boom},
		"a member": {roles: map[string]string{"admin": "admin"}, getErr: boom},
	} {
		if runners, err := Runners(t.Context(), src, "o"); runners != nil || !errors.Is(err, boom) {
			t.Errorf("%s: %+v %v", name, runners, err)
		}
	}
	if runs, err := Runs(t.Context(), orgRows{roles: map[string]string{"admin": "admin"}, getErr: boom}, "o", "admin"); runs || !errors.Is(err, boom) {
		t.Errorf("runs: %v %v", runs, err)
	}
}
