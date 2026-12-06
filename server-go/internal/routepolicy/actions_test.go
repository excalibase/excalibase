package routepolicy

import (
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/authz"
)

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

// The file lists every action and its rung. A policy stores action names, so
// adding, renaming or moving one is a change to that file, seen in review.
func TestActionCatalogueIsPinned(t *testing.T) {
	pinned, err := os.ReadFile("testdata/actions.golden")
	if err != nil {
		t.Fatal(err)
	}
	declared := map[string]bool{}
	for _, row := range Table() {
		if row.Action != "" {
			declared[string(row.Action)+"\t"+rung(row)] = true
		}
	}
	want := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(pinned)), "\n") {
		want[line] = true
		if !declared[line] {
			t.Errorf("pinned but not declared by any row: %q", line)
		}
	}
	extra := make([]string, 0)
	for line := range declared {
		if !want[line] {
			extra = append(extra, line)
		}
	}
	sort.Strings(extra)
	for _, line := range extra {
		t.Errorf("declared by a row but not pinned in testdata/actions.golden: %q", line)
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
