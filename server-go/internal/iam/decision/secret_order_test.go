package decision

import (
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

func secretRow() routepolicy.Row {
	row := sessionRow(authz.DatabaseGetCredentials)
	row.Discloses = routepolicy.Secret
	return row
}

// The live gates check membership before the secret rule, so a read-only token of someone outside the
// org is told the project is not there, not that its credentials need a write-capable key.
func TestAReadOnlyOutsiderMeetsMembershipBeforeTheSecretRule(t *testing.T) {
	in := projectInput(secretRow())
	in.Caller.ReadOnly = true
	got := Decide(in)
	if got.Allowed || got.Status != http.StatusNotFound || got.Reason != ReasonNotAMember {
		t.Errorf("an outsider's read-only token on a secret route: %+v", got)
	}
}

func TestAReadOnlyMemberIsRefusedTheSecret(t *testing.T) {
	in := projectInput(secretRow(), grantsOf(domain.OrgRoleOwner)...)
	in.Caller.ReadOnly = true
	got := Decide(in)
	if got.Allowed || got.Status != http.StatusForbidden || got.Reason != ReasonSecretForReadOnly {
		t.Errorf("a member's read-only token on a secret route: %+v", got)
	}
}
