//go:build integration

package main

import (
	"net/http"
	"testing"
)

// Bug 24: POST /api/projects/{id}/databases is mounted and is the route Studio's "Add database" uses, with the
// project's own (prj-) id. Case 41 of the install matrix filled the route with a database id and read the 404 as
// "not mounted"; the 404 is the IAM gate refusing a database id on a container-level action, by design.
// This pins both halves against the real router and a real platform database.
func TestAddDatabaseRoute_IsMountedForTheProjectIdAndRefusesADatabaseId(t *testing.T) {
	world := newPGWorld(t)
	owner := world.signUp("adbowner")
	developer := world.signUp("adbdev")
	stranger := world.signUp("adbstranger")
	org := world.createOrg(owner, "adborg")
	world.join(org, owner, developer, "developer")
	project := world.project(owner, org, "adbshop")
	add := func(token, id string) int {
		code, _ := world.call(token, http.MethodPost, "/api/projects/"+id+"/databases", "{}")
		return code
	}

	// An empty body is answered by the handler's own settings check: a 400 proves the request got through every gate.
	if got := add(owner.session, project.container); got != http.StatusBadRequest {
		t.Errorf("the owner, with the project's id: %d, want 400 from the handler (the route is mounted)", got)
	}
	if got := add(developer.session, project.container); got != http.StatusForbidden {
		t.Errorf("a developer: %d, want 403 (adding a database needs an org admin)", got)
	}
	if got := add(stranger.session, project.container); got != http.StatusNotFound {
		t.Errorf("a stranger: %d, want 404", got)
	}
	// A database id cannot name the project it belongs to: refused before the handler, whatever the role.
	for name, id := range map[string]string{"a database key": project.key, "a database alias": project.alias} {
		if got := add(owner.session, id); got != http.StatusNotFound {
			t.Errorf("the owner, with %s: %d, want 404", name, got)
		}
	}
}
