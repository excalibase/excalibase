package membership

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/authz"
)

// RunnerSource reads an org's members and one of them.
type RunnerSource interface {
	Getter
	MemberLister
}

// Runner is a member who can run the org as an Admin or an Owner does.
type Runner struct {
	UserID string
	// Owns is whether they may also hand the org on.
	Owns bool
}

// runsAnOrg is an action Admins and Owners hold and Developers do not; it answers by role or by policy alike.
const runsAnOrg = authz.DatabaseCreate

// ownsAnOrg is an action only Owners hold: it names which runner is one.
const ownsAnOrg = authz.OrgTransferOwnership

// Runs reports whether the person can run the org. Someone who is no member cannot; an error is "could not tell".
func Runs(ctx context.Context, src Getter, orgID, userID string) (bool, error) {
	member, err := Of(ctx, src, orgID, userID)
	if IsAbsent(err) {
		return false, nil
	}
	if err != nil || member == nil {
		return false, err
	}
	return member.Holds(runsAnOrg), nil
}

// Runners lists the members who can run the org.
func Runners(ctx context.Context, src RunnerSource, orgID string) ([]Runner, error) {
	listed, err := Members(ctx, src, orgID)
	if err != nil {
		return nil, err
	}
	var runners []Runner
	for _, row := range listed {
		member, err := Of(ctx, src, orgID, row.UserID)
		if IsAbsent(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if member != nil && member.Holds(runsAnOrg) {
			runners = append(runners, Runner{UserID: row.UserID, Owns: member.Holds(ownsAnOrg)})
		}
	}
	return runners, nil
}
