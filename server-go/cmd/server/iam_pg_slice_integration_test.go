//go:build integration

package main

import (
	"fmt"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/iam/shadow"
)

// sliceRoute is one request, with {o} for the org and {p} for the project spelling.
type sliceRoute struct {
	method, path, body string
}

var sliceRoutes = []sliceRoute{
	{"GET", "/api/projects", ""},
	{"POST", "/api/projects", `{"orgId":"{o}","name":"shop"}`},
	{"POST", "/api/provision/", `{"projectName":"shop","orgId":"{o}","databaseType":"POSTGRESQL","postgresVersion":"17"}`},
	{"GET", "/api/orgs/", ""},
	{"GET", "/api/orgs/{o}/", ""},
	{"GET", "/api/orgs/{o}/members/", ""},
	{"GET", "/api/orgs/{o}/invites", ""},
	{"POST", "/api/orgs/{o}/members/", "{}"},
	{"PATCH", "/api/orgs/{o}/members/nobody", `{"role":"nonsense"}`},
	{"GET", "/api/orgs/{o}/projects/{p}/members/", ""},
	{"POST", "/api/orgs/{o}/projects/{p}/members/", "{}"},
	{"GET", "/api/projects/{p}/services", ""},
	{"POST", "/api/projects/{p}/databases", "{}"},
	{"GET", "/api/provision/{p}/", ""},
	{"GET", "/api/provision/{p}/cluster", ""},
	{"GET", "/api/provision/{p}/credentials", ""},
	{"PUT", "/api/provision/{p}/maintenance-window", "{}"},
	{"PATCH", "/api/provision/{p}/deletion-protection", `{"enabled":true}`},
}

// sliceCell is one request of one caller and what both sides said.
type sliceCell struct {
	caller         string
	route          sliceRoute
	project, spell string
	path           string
	real           int
	body           string
	results        []shadow.Result
}

func (c sliceCell) String() string {
	line := fmt.Sprintf("%s %s as %s [%s/%s]: real=%d %.70s", c.route.method, c.path, c.caller, c.project, c.spell, c.real, strings.TrimSpace(c.body))
	for _, r := range c.results {
		line += fmt.Sprintf(" | %s %s decision=%d %s", r.Kind, r.Direction, r.Decision, r.Reason)
	}
	return line
}

// decided is the one result a cell must have: compared, or skipped for a server error.
func (c sliceCell) decided() (shadow.Result, bool) {
	if len(c.results) != 1 {
		return shadow.Result{}, false
	}
	result := c.results[0]
	return result, result.Kind == shadow.KindCompared || result.Kind == shadow.KindSkippedStatus
}

func (c sliceCell) agrees() bool {
	result, ok := c.decided()
	return ok && (result.Kind == shadow.KindSkippedStatus || !result.Direction.Mismatch())
}

func (w *sliceWorld) spellings(project pgProject) map[string]string {
	return map[string]string{"key": project.key, "alias": project.alias, "container": project.container}
}

// drive sends every route as every caller, for each project in each spelling of its id. A route that
// names no project is sent once.
func (w *sliceWorld) drive() []sliceCell {
	var cells []sliceCell
	projects := map[string]pgProject{"alpha": w.alpha, "beta": w.beta, "gamma": w.gamma}
	for _, caller := range w.callers {
		for _, route := range sliceRoutes {
			for projectName, project := range projects {
				for spelling, id := range w.spellings(project) {
					if sentOnce(route, projectName, spelling) {
						continue
					}
					cells = append(cells, w.send(caller, route, projectName, spelling, id))
				}
			}
		}
	}
	return cells
}

// sentOnce is a repeat of a route that names no project: only alpha's key is sent.
func sentOnce(route sliceRoute, projectName, spelling string) bool {
	return !strings.Contains(route.path, "{p}") && (projectName != "alpha" || spelling != "key")
}

func (w *sliceWorld) send(caller sliceCaller, route sliceRoute, projectName, spelling, id string) sliceCell {
	path := strings.NewReplacer("{o}", w.orgA, "{p}", id).Replace(route.path)
	code, body := w.call(caller.token, route.method, path, strings.NewReplacer("{o}", w.orgA).Replace(route.body))
	return sliceCell{caller: caller.name, route: route, project: projectName, spell: spelling, path: path, real: code, body: body, results: w.sink.take()}
}
