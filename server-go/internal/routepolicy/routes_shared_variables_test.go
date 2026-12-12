package routepolicy

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
)

func TestSharedVariableRowsNameTheirActionsAndRungs(t *testing.T) {
	type want struct {
		action authz.Action
		rung   string
	}
	rows := map[string]want{
		get[0] + " " + sharedVariablesPattern:            {authz.ProjectGetSharedVariables, roleViewer},
		put[0] + " " + sharedVariablesPattern + "{name}": {authz.ProjectUpdateSharedVariables, roleDeveloper},
		del[0] + " " + sharedVariablesPattern + "{name}": {authz.ProjectUpdateSharedVariables, roleDeveloper},
	}
	if len(sharedVariableRows) != len(rows) {
		t.Fatalf("%d rows, want %d", len(sharedVariableRows), len(rows))
	}
	for _, row := range sharedVariableRows {
		key := row.Methods[0] + " " + row.Pattern
		expected, known := rows[key]
		if !known {
			t.Errorf("unexpected row %s", key)
			continue
		}
		if row.Action != expected.action || row.MinRole != expected.rung {
			t.Errorf("%s: action %q rung %q, want %q on %q", key, row.Action, row.MinRole, expected.action, expected.rung)
		}
	}
}

// A Viewer sees which variables exist; only a Developer or above reads a value, and that
// second action is the one a handler checks.
func TestSharedVariableValuesAreForDeveloperAndAbove(t *testing.T) {
	for _, role := range orgRoles {
		wantNames := auth.OrgRoleAtLeast(role, roleViewer)
		wantValues := auth.OrgRoleAtLeast(role, roleDeveloper)
		if got := RoleHolds(role, authz.ProjectGetSharedVariables); got != wantNames {
			t.Errorf("%s lists shared variables: got %v", role, got)
		}
		if got := RoleHolds(role, authz.ProjectReadSharedVariableValues); got != wantValues {
			t.Errorf("%s reads shared values: got %v", role, got)
		}
		if got := RoleHolds(role, authz.ProjectUpdateSharedVariables); got != wantValues {
			t.Errorf("%s changes shared variables: got %v", role, got)
		}
	}
}

// No service token may reach a project's shared values: the rows name no capability, so the capability gate
// refuses every capability token, as it does for the app variable rows.
func TestSharedVariableRowsAreClosedToServiceTokens(t *testing.T) {
	for _, row := range sharedVariableRows {
		if row.Capability != "" || row.ServiceOnly || row.Bootstrap {
			t.Errorf("%s %s: a service token may reach the shared variables", row.Methods[0], row.Pattern)
		}
		token := Principal{Capabilities: []string{"secrets:read:projects/proj-a/*"}}
		if got := Expect(row, row.Methods[0], token); got != Deny403 {
			t.Errorf("%s %s: capability token expectation %v, want Deny403", row.Methods[0], row.Pattern, got)
		}
	}
}
