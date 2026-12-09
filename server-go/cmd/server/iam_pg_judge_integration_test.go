//go:build integration

package main

import (
	"net/http"
	"sort"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/iam/decision"
	"github.com/excalibase/provisioning-poc/internal/iam/shadow"
)

// servedSpellings is, for the routes that do not take every spelling of a project id, the ones they take.
// The router rewrites a db- id only under /api/projects/, so the other routes know a database by its key;
// the container-level routes take a container id and refuse a database's. TestOwnerIsServedExactlyTheSpellingsTheTableNames
// holds the table to the live answers of the one caller who is allowed everything.
var servedSpellings = map[string][]string{
	"/api/provision/{p}/":                    {"key"},
	"/api/provision/{p}/cluster":             {"key"},
	"/api/provision/{p}/credentials":         {"key"},
	"/api/provision/{p}/maintenance-window":  {"key"},
	"/api/provision/{p}/deletion-protection": {"key"},
	"/api/orgs/{o}/projects/{p}/members/":    {"key"},
	"/api/projects/{p}/databases":            {"container"},
}

func (c sliceCell) servedSpelling() bool {
	served, restricted := servedSpellings[c.route.path]
	return !restricted || containsString(served, c.spell)
}

func containsString(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

const (
	classSpelling        = "the route does not take this spelling of the project id; the decision cannot name the resource and refuses"
	classSpellingAllowed = "the route does not take this spelling of the project id and refuses; the decision allows it, as it allows the same caller on a spelling the route serves"
	classRoleFirst       = "an org route naming another org's project: the live route checks the role first (403), the decision the project first (404)"
)

// explained is why a cell that disagrees is still not a fault of the decision, or "" when nothing explains it.
// Each class is exact: it names the answers on both sides, so a cell that drifts out of it fails.
func (c sliceCell) explained(allowedServed map[string]bool) string {
	result, ok := c.decided()
	if !ok {
		return ""
	}
	switch {
	case !c.servedSpelling() && c.refusedLive() && result.Decision != 0:
		return classSpelling
	case !c.servedSpelling() && c.refusedLive() && result.Decision == 0 && allowedServed[c.twinKey()]:
		return classSpellingAllowed
	case c.project == "gamma" && strings.HasPrefix(c.route.path, "/api/orgs/{o}/projects/{p}/members") &&
		c.real == http.StatusForbidden && result.Reason == string(decision.ReasonUnresolved):
		return classRoleFirst
	}
	return ""
}

// refusedLive is a live answer in the 4xx range. A 2xx the decision refuses is the live server allowing
// more than the policy, which no exemption may hide.
func (c sliceCell) refusedLive() bool {
	return c.real >= http.StatusBadRequest && c.real < http.StatusInternalServerError
}

func (c sliceCell) isTenantRoute() bool {
	return c.namesOrg() || strings.Contains(c.route.path, "{p}")
}

// namesOrg is a route about the org, whether the path or the body names it.
func (c sliceCell) namesOrg() bool {
	return strings.Contains(c.route.path, "{o}") || strings.Contains(c.route.body, "{o}")
}

type sliceReport struct {
	agreed, skipped int
	explained       map[string]int
	faults          []string
	statuses        map[int]int
}

// judge sorts the cells of the callers whose access the live server reads too.
func judgeSlice(cells []sliceCell) *sliceReport {
	report := &sliceReport{explained: map[string]int{}, statuses: map[int]int{}}
	allowedServed := decisionAllowsOnServedSpelling(cells)
	for _, cell := range cells {
		report.statuses[cell.real]++
		result, ok := cell.decided()
		switch {
		case !ok:
			report.faults = append(report.faults, "not decided: "+cell.String())
		case result.Kind == shadow.KindSkippedStatus && result.Decision == 0:
			report.skipped++
		case result.Kind == shadow.KindSkippedStatus:
			report.faults = append(report.faults, "a server error the decision refuses: "+cell.String())
		case cell.agrees():
			report.agreed++
		case cell.explained(allowedServed) != "":
			report.explained[cell.explained(allowedServed)]++
		default:
			report.faults = append(report.faults, cell.String())
		}
	}
	sort.Strings(report.faults)
	return report
}

// twinKey names a cell without its spelling of the project id.
func (c sliceCell) twinKey() string {
	return c.caller + " " + c.route.method + " " + c.route.path + " " + c.project
}

// decisionAllowsOnServedSpelling is every caller, route and project the decision allows on a spelling the route serves.
func decisionAllowsOnServedSpelling(cells []sliceCell) map[string]bool {
	allowed := map[string]bool{}
	for _, cell := range cells {
		if result, ok := cell.decided(); ok && cell.servedSpelling() && result.Decision == 0 {
			allowed[cell.twinKey()] = true
		}
	}
	return allowed
}
