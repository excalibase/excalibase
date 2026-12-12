package routepolicy

import (
	"flag"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/authz"
)

const goldenActions = "testdata/actions.golden"

var updateGolden = flag.Bool("update", false, "rewrite testdata/actions.golden from the table")

// policed reports whether the row answers a person or their key. A route only
// a platform service's capability token may call has no action to grant.
func policed(row Row) bool {
	return row.Auth == AuthSession && !row.ServiceOnly
}

// rung is what the row asks of the caller today.
func rung(row Row) string {
	switch {
	case row.Permission != "":
		return authz.ServicePlatform + ":" + row.Permission
	case row.MinRole != "":
		return row.MinRole
	case row.BodyOrgRole != "":
		return row.BodyOrgRole
	case row.Param != "":
		return "member"
	default:
		return "any"
	}
}

func TestEveryPolicedRowDeclaresAnAction(t *testing.T) {
	for _, row := range Table() {
		switch {
		case policed(row) && row.Action == "":
			t.Errorf("%v %s declares no action", row.Methods, row.Pattern)
		case policed(row) && row.Action.Service() == "":
			t.Errorf("%v %s: %q is not <service>:<Verb> of a known service", row.Methods, row.Pattern, row.Action)
		case !policed(row) && row.Action != "":
			t.Errorf("%v %s declares %q but answers no person or key", row.Methods, row.Pattern, row.Action)
		}
	}
}

// While roles decide, one action cannot be on two rungs: a role would hold it
// on one route and lack it on another.
func TestEachActionSitsOnOneRung(t *testing.T) {
	rungs := map[authz.Action]string{}
	for _, row := range Table() {
		if row.Action == "" {
			continue
		}
		first, seen := rungs[row.Action]
		if !seen {
			rungs[row.Action] = rung(row)
			continue
		}
		if first != rung(row) {
			t.Errorf("%s is on rung %s and, at %v %s, on rung %s", row.Action, first, row.Methods, row.Pattern, rung(row))
		}
	}
}

// A platform action cannot be granted, so it must name every staff route and
// nothing else; an account or catalog action must not name a tenant's route.
func TestActionServiceMatchesWhatTheRowGuards(t *testing.T) {
	for _, row := range Table() {
		if row.Action == "" {
			continue
		}
		service := row.Action.Service()
		if (service == authz.ServicePlatform) != (row.Permission != "") {
			t.Errorf("%v %s: action %s, platform permission %q", row.Methods, row.Pattern, row.Action, row.Permission)
		}
		tenantless := service == authz.ServiceSelf || service == authz.ServiceCatalog
		if tenantless && row.Param != "" {
			t.Errorf("%v %s: %s names no tenant, the row names %q", row.Methods, row.Pattern, row.Action, row.Param)
		}
	}
}

// The file lists every route with its action and rung. A policy stores action
// names, so adding, renaming, moving or relabelling one is a change to that
// file, seen in review. Rewrite it with: go test ./internal/routepolicy -update
func TestActionCatalogueIsPinned(t *testing.T) {
	declared := declaredRouteActions()
	got := strings.Join(declared, "\n") + "\n"
	if *updateGolden {
		if err := os.WriteFile(goldenActions, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	pinned, err := os.ReadFile(goldenActions)
	if err != nil {
		t.Fatal(err)
	}
	if got == string(pinned) {
		return
	}
	want := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(pinned)), "\n") {
		want[line] = true
	}
	for _, line := range declared {
		if !want[line] {
			t.Errorf("declared by a row but not pinned: %q", line)
		}
		delete(want, line)
	}
	for line := range want {
		t.Errorf("pinned but not declared by any row: %q", line)
	}
	if !t.Failed() {
		t.Error("the pinned file is out of order; rewrite it with -update")
	}
}

// declaredRouteActions is one "METHOD pattern action rung" line per route that
// declares an action, ordered by pattern and then method, then one line per
// action a handler checks.
func declaredRouteActions() []string {
	type route struct{ pattern, method, line string }
	routes := make([]route, 0, 512)
	for _, row := range Table() {
		if row.Action == "" {
			continue
		}
		for _, method := range row.Methods {
			line := strings.Join([]string{method, row.Pattern, string(row.Action), rung(row)}, "\t")
			routes = append(routes, route{row.Pattern, method, line})
		}
	}
	sort.Slice(routes, func(i, j int) bool {
		if routes[i].pattern != routes[j].pattern {
			return routes[i].pattern < routes[j].pattern
		}
		return routes[i].method < routes[j].method
	})
	lines := make([]string, len(routes), len(routes)+len(checkedInHandlers))
	for i, each := range routes {
		lines[i] = each.line
	}
	checks := make([]string, 0, len(checkedInHandlers))
	for action, role := range checkedInHandlers {
		checks = append(checks, strings.Join([]string{"CHECK", "in a handler", string(action), role}, "\t"))
	}
	sort.Strings(checks)
	return append(lines, checks...)
}

// The catalogue is what a policy may name, so it must be the table's actions
// exactly: none a route or handler uses is missing, none is listed unused.
func TestTableActionsAreTheCatalogue(t *testing.T) {
	used := map[authz.Action]bool{}
	for action := range checkedInHandlers {
		used[action] = true
	}
	for _, row := range Table() {
		if row.Action != "" {
			used[row.Action] = true
		}
	}
	listed := map[authz.Action]bool{}
	for _, action := range authz.All() {
		listed[action] = true
		if !used[action] {
			t.Errorf("%s is in the catalogue but no route or handler check declares it", action)
		}
	}
	for action := range used {
		if !listed[action] {
			t.Errorf("%s is declared by a route but missing from the catalogue", action)
		}
	}
}

// Creating a project names its org in the body, so no path gate holds the
// role: the row states the role the handler demands, and that is its rung.
func TestBodyOrgRoleIsTheRung(t *testing.T) {
	gated := 0
	for _, row := range Table() {
		if row.BodyOrgRole == "" {
			continue
		}
		gated++
		if row.Param != "" || row.MinRole != "" || row.Permission != "" {
			t.Errorf("%v %s: a body-org role stands alone, without a path tenant, role or permission", row.Methods, row.Pattern)
		}
		if rung(row) != row.BodyOrgRole {
			t.Errorf("%v %s: rung %s is not the body-org role %s", row.Methods, row.Pattern, rung(row), row.BodyOrgRole)
		}
	}
	if gated != 2 {
		t.Errorf("%d rows carry a body-org role, want the two that create a project", gated)
	}
	if got := rung(Row{BodyOrgRole: roleAdmin}); got != roleAdmin {
		t.Errorf("a row gated on the body's org sits on rung %q, want %q", got, roleAdmin)
	}
}

// Holding an action must mean one thing: it either hands over a secret or it
// does not, on every route it names.
func TestNoActionMixesSecretAndPlainReads(t *testing.T) {
	disclosed := map[authz.Action]Disclosure{}
	for _, row := range Table() {
		if row.Action == "" || row.Discloses == "" {
			continue
		}
		first, seen := disclosed[row.Action]
		if !seen {
			disclosed[row.Action] = row.Discloses
			continue
		}
		if first != row.Discloses {
			t.Errorf("%s reads %s elsewhere and %s at %v %s", row.Action, first, row.Discloses, row.Methods, row.Pattern)
		}
	}
}

func TestSSHTunnelRowsNameTheirActions(t *testing.T) {
	want := map[string]authz.Action{
		get[0] + " " + sshTunnelSwitchPattern: authz.DatabaseGetSSHTunnel,
		put[0] + " " + sshTunnelSwitchPattern: authz.DatabaseSetSSHTunnel,
	}
	for _, row := range sshTunnelRows {
		key := row.Methods[0] + " " + row.Pattern
		if row.Action != want[key] {
			t.Errorf("%s: action %q, want %q", key, row.Action, want[key])
		}
	}
}

func TestSSHKeyRowsNameTheirActions(t *testing.T) {
	want := map[string]authz.Action{
		get[0] + " /api/auth/ssh-keys/":           authz.SelfListSSHKeys,
		del[0] + " /api/auth/ssh-keys/{keyId}":    authz.SelfRevokeSSHKey,
		post[0] + " /api/auth/ssh-keys/challenge": authz.SelfChallengeSSHKey,
		post[0] + " /api/auth/ssh-keys/":          authz.SelfAddSSHKey,
		post[0] + " /api/auth/ssh-keys/confirm":   authz.SelfConfirmSSHKey,
	}
	for _, row := range sshKeyRows {
		key := row.Methods[0] + " " + row.Pattern
		if row.Action != want[key] {
			t.Errorf("%s: action %q, want %q", key, row.Action, want[key])
		}
	}
}

func TestStudioAccountRowsNameTheirActions(t *testing.T) {
	want := map[string]authz.Action{
		post[0] + " /api/auth/password":             authz.SelfChangePassword,
		get[0] + " /api/auth/email-change":          authz.SelfChangeEmail,
		post[0] + " /api/auth/email-change":         authz.SelfChangeEmail,
		del[0] + " /api/auth/email-change":          authz.SelfChangeEmail,
		get[0] + " /api/auth/email-change/undone":   authz.SelfChangeEmail,
		post[0] + " /api/auth/email-change/confirm": authz.SelfChangeEmail,
		post[0] + " /api/auth/email-change/revert":  "",
	}
	seen := map[string]bool{}
	for _, row := range studioAccountRows {
		key := row.Methods[0] + " " + row.Pattern
		seen[key] = true
		if want[key] != row.Action {
			t.Errorf("%s: action %q, want %q", key, row.Action, want[key])
		}
		if (row.Auth == AuthSession) != row.SessionOnly {
			t.Errorf("%s: every signed-in account route is session-only", key)
		}
	}
	for key := range want {
		if !seen[key] {
			t.Errorf("no row for %s", key)
		}
	}
}
