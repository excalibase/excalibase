package decision

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/authz"
)

func TestOrgLevel_OnlyActionsTheOrgDecides(t *testing.T) {
	cases := map[authz.Action]bool{
		authz.OrgUpdate:                true,
		authz.ProjectGet:               false,
		authz.DatabaseCreateServiceKey: false,
		authz.Action("made:Up"):        false,
	}
	for action, want := range cases {
		if got := OrgLevel(action); got != want {
			t.Errorf("OrgLevel(%s) = %v, want %v", action, got, want)
		}
	}
}
