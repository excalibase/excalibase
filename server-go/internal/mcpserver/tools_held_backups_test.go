package mcpserver

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/features"
)

const (
	heldOrgA    = "org-a"
	heldListA   = "/api/orgs/" + heldOrgA + "/retained-backups"
	heldRestore = heldListA + "/hb-1/restore"
)

func heldBackupRouteCases() []routeCase {
	on := []features.Feature{features.ProjectContainers}
	return []routeCase{
		{
			name: "list_held_backups", tool: "list_held_backups", args: map[string]any{"org_id": heldOrgA}, features: on,
			setup: func(f *fakeRoutes) {
				f.on(http.MethodGet, heldListA, 200, `{"backups":[{"id":"hb-1","restorable":true,"downloadable":true}],"retentionDays":14}`)
			},
			expect: []string{"GET " + heldListA},
			check: func(t *testing.T, _ []recordedCall, out map[string]any) {
				if list, _ := out["backups"].([]any); len(list) != 1 {
					t.Fatalf("out = %v", out)
				}
			},
		},
		{
			name: "restore_held_backup", tool: "restore_held_backup", features: on,
			args: map[string]any{"org_id": heldOrgA, "backup_id": "hb-1", "database_name": "restored"},
			setup: func(f *fakeRoutes) {
				f.on(http.MethodPost, heldRestore, 202, `{"databaseId":"abc","status":"PROVISIONING","projectId":"prj-1"}`)
			},
			expect: []string{"POST " + heldRestore},
			check: func(t *testing.T, calls []recordedCall, out map[string]any) {
				if !strings.Contains(calls[0].Body, `"databaseName":"restored"`) {
					t.Errorf("body = %s", calls[0].Body)
				}
				if out["databaseId"] != "abc" || !strings.Contains(out["poll"].(string), "RESTORING") {
					t.Errorf("out = %v", out)
				}
			},
		},
	}
}

func TestHeldBackupToolsAreDarkWhileProjectContainersAreOff(t *testing.T) {
	_, refused := containerSession(t, newFakeRoutes(), writeCaller())
	for _, name := range []string{"list_held_backups", "restore_held_backup"} {
		if !refused(name, map[string]any{"org_id": heldOrgA, "backup_id": "hb-1"}) {
			t.Errorf("%s answered with the flag off", name)
		}
	}
}

// The control of the refusals below: the same call, flag on, free connection, goes to its route.
func TestARestoreOfAHeldBackupReachesItsRouteOnAFreeConnection(t *testing.T) {
	routes := newFakeRoutes()
	routes.on(http.MethodPost, heldRestore, 202, `{"databaseId":"abc"}`)
	routes, refused := containerSession(t, routes, writeCaller(), features.ProjectContainers)
	if refused("restore_held_backup", map[string]any{"org_id": heldOrgA, "backup_id": "hb-1"}) || len(routes.calls) != 1 {
		t.Fatalf("calls = %v", routes.calls)
	}
}

func TestHeldBackupToolsRefuseAConnectionLimitedToOneProjectAndBadIDs(t *testing.T) {
	bound := writeCaller()
	bound.Project = testContainer
	routes, refused := containerSession(t, newFakeRoutes(), bound, features.ProjectContainers)
	if !refused("list_held_backups", map[string]any{"org_id": heldOrgA}) || !refused("restore_held_backup", map[string]any{"org_id": heldOrgA, "backup_id": "hb-1"}) {
		t.Error("a bound connection reached the org's held backups")
	}
	free, refusedFree := containerSession(t, newFakeRoutes(), writeCaller(), features.ProjectContainers)
	for _, args := range []map[string]any{{"org_id": "../x", "backup_id": "hb-1"}, {"org_id": heldOrgA, "backup_id": "hb-1/../../x"}, {"org_id": heldOrgA}} {
		if !refusedFree("restore_held_backup", args) {
			t.Errorf("%v was sent", args)
		}
	}
	if len(routes.calls)+len(free.calls) != 0 {
		t.Errorf("a refused call reached the router: %v %v", routes.calls, free.calls)
	}
}

func TestARestoreOfAHeldBackupIsNotOfferedToAReadOnlyConnection(t *testing.T) {
	settings := testSettings
	settings.Features = features.NewStatic(features.ProjectContainers)
	cs := sessionWith(t, newFakeRoutes(), &recordingAudit{}, readOnlyCaller(), settings)
	listed, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tool := range listed.Tools {
		names[tool.Name] = true
	}
	if names["restore_held_backup"] || !names["list_held_backups"] {
		t.Errorf("read-only tools = %v", names)
	}
}

func TestThereIsNoToolThatHandsOutADownloadLink(t *testing.T) {
	for _, entry := range catalogue() {
		if strings.Contains(entry.name, "download") && strings.Contains(entry.name, "backup") {
			t.Errorf("%s hands a signed link to a customer's whole database to an AI conversation", entry.name)
		}
	}
}
