package mcpserver

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/features"
)

// routeCases is every tool's routing case: the long-standing ones and the
// tools added since.
func routeCases() []routeCase {
	cases := append(append(baseRouteCases(), appManageRouteCases()...), authFlowRouteCases()...)
	cases = append(cases, slowQueryRouteCases()...)
	cases = append(cases, backfillRouteCases()...)
	cases = append(append(append(cases, sitesRouteCases()...), siteDomainRouteCases()...), siteBuildRouteCases()...)
	cases = append(append(cases, siteGitRouteCases()...), appMoreRouteCases()...)
	cases = append(cases, fnStorageRouteCases()...)
	cases = append(cases, sdkKeyRouteCases()...)
	cases = append(append(cases, sitePreviewRouteCases()...), appPreviewRouteCases()...)
	cases = append(cases, monitoringRouteCases()...)
	cases = append(cases, authSettingsRouteCases()...)
	cases = append(cases, activityRouteCases()...)
	cases = append(cases, advisorRouteCases()...)
	cases = append(cases, dbAllowListRouteCases()...)
	cases = append(cases, dbBansRouteCases()...)
	cases = append(cases, databaseCopiesRouteCases()...)
	cases = append(cases, databaseServerlessRouteCases()...)
	cases = append(append(cases, projectContainerRouteCases()...), multiDatabaseRouteCases()...)
	cases = append(append(cases, schemaImpactRouteCases()...), iamRouteCases()...)
	cases = append(cases, heldBackupRouteCases()...)
	cases = append(cases, sharedVariableRouteCases()...)
	cases = append(cases, siteVariableRouteCases()...)
	return append(cases, s3KeyRouteCases()...)
}

func slowQueryRouteCases() []routeCase {
	return []routeCase{
		{
			name: "get_slow_queries", tool: "get_slow_queries", args: map[string]any{"project_id": testProjectA, "sort": "mean", "limit": 5},
			setup: func(f *fakeRoutes) {
				f.on(http.MethodGet, provisionA+"/slow-queries/", 200, `{"engine":"postgresql","enabled":true,"sort":"mean","queries":[]}`)
			},
			expect: []string{"GET " + provisionA + "/slow-queries/?limit=5&sort=mean"},
		},
		{
			name: "get_slow_queries by default", tool: "get_slow_queries", args: map[string]any{"project_id": testProjectA},
			setup: func(f *fakeRoutes) {
				f.on(http.MethodGet, provisionA+"/slow-queries/", 200, `{"engine":"postgresql","enabled":false,"sort":"total","queries":[]}`)
			},
			expect: []string{"GET " + provisionA + "/slow-queries/?sort=total"},
			check: func(t *testing.T, _ []recordedCall, out map[string]any) {
				if note, _ := out["next"].(string); !strings.Contains(note, "Studio") {
					t.Errorf("statistics off says nothing of how to turn them on: %v", out)
				}
			},
		},
	}
}

func appManageRouteCases() []routeCase {
	return []routeCase{
		{
			name: "update_app", tool: "update_app", args: map[string]any{"project_id": testProjectA, "app_id": "web", "port": 3000},
			setup: func(f *fakeRoutes) {
				f.on(http.MethodGet, projectsA+"/apps/web/", 200, storedWeb)
				f.on(http.MethodPatch, projectsA+"/apps/web/", 200, `{"id":"web","version":8}`)
			},
			expect: []string{"GET " + projectsA + "/apps/web/", "PATCH " + projectsA + "/apps/web/"},
		},
		{
			name: "promote_read_replica", tool: "promote_read_replica", args: map[string]any{"project_id": testProjectA, "replica_id": "proj-rep00001"},
			features: []features.Feature{features.ReadReplicas},
			setup: func(f *fakeRoutes) {
				f.on(http.MethodPost, provisionA+"/replicas/proj-rep00001/promote", 202, realPromotionAnswer("proj-rep00001", false))
			},
			expect: []string{"GET " + projectsA + "/access/", "GET " + provisionA + "/replicas/", "POST " + provisionA + "/replicas/proj-rep00001/promote"},
			check: func(t *testing.T, _ []recordedCall, out map[string]any) {
				if out["state"] != "running" || !strings.Contains(fmt.Sprint(out["poll"]), "get_read_replica_promotion") {
					t.Fatalf("the answer lacks the state or the poll hint: %v", out)
				}
			},
		},
		{
			name: "get_read_replica_promotion", tool: "get_read_replica_promotion", args: map[string]any{"project_id": testProjectA, "replica_id": "proj-rep00001"},
			features: []features.Feature{features.ReadReplicas},
			setup: func(f *fakeRoutes) {
				f.on(http.MethodGet, provisionA+"/replicas/proj-rep00001/promotion", 200, realPromotionAnswer("proj-rep00001", true))
			},
			expect: []string{"GET " + provisionA + "/replicas/proj-rep00001/promotion"},
			check: func(t *testing.T, _ []recordedCall, out map[string]any) {
				if out["state"] != "done" || out["replicaId"] != "proj-rep00001" {
					t.Fatalf("out = %v", out)
				}
			},
		},
		{
			name: "delete_app", tool: "delete_app", args: map[string]any{"project_id": testProjectA, "app_id": "web"},
			setup:  func(f *fakeRoutes) { f.on(http.MethodDelete, projectsA+"/apps/web/", 204, ``) },
			expect: []string{"GET " + projectsA + "/access/", "GET " + projectsA + "/apps/web/", "DELETE " + projectsA + "/apps/web/"},
		},
	}
}

// testS3KeyID is shaped as a key id; repeated digits keep secret scanners quiet.
var testS3KeyID = s3KeyOne

func s3KeyRouteCases() []routeCase {
	return []routeCase{
		{
			name: "list_s3_keys", tool: "list_s3_keys", args: map[string]any{"project_id": testProjectA},
			features: []features.Feature{features.S3},
			setup: func(f *fakeRoutes) {
				f.on(http.MethodGet, projectsA+"/storage/s3-keys", 200, `{"keys":[],"endpoint":"https://s3.example.test","region":"us-east-1"}`)
			},
			expect: []string{"GET " + projectsA + "/storage/s3-keys"},
		},
		{
			name: "revoke_s3_key", tool: "revoke_s3_key",
			args:     map[string]any{"project_id": testProjectA, "key_id": testS3KeyID},
			features: []features.Feature{features.S3},
			setup: func(f *fakeRoutes) {
				f.on(http.MethodDelete, projectsA+"/storage/s3-keys/"+testS3KeyID, 204, ``)
			},
			expect: []string{"GET " + projectsA + "/access/", "GET " + projectsA + "/storage/s3-keys", "DELETE " + projectsA + "/storage/s3-keys/" + testS3KeyID},
		},
	}
}

func backfillRouteCases() []routeCase {
	on := []features.Feature{features.Backfill}
	base := "/api/schema/" + testProjectA + "/backfills"
	return []routeCase{
		{
			name: "start_backfill", tool: "start_backfill", features: on,
			args:   map[string]any{"project_id": testProjectA, "sql": "UPDATE orders SET total = 0 WHERE total IS NULL", "batch_size": 500},
			setup:  func(f *fakeRoutes) { f.on(http.MethodPost, base, 202, `{"id":"bf-1","status":"running"}`) },
			expect: []string{"POST " + base},
		},
		{
			name: "list_backfills", tool: "list_backfills", features: on, args: map[string]any{"project_id": testProjectA},
			setup: func(f *fakeRoutes) { f.on(http.MethodGet, base, 200, `[]`) }, expect: []string{"GET " + base},
		},
		{
			name: "list_backfills one", tool: "list_backfills", features: on, args: map[string]any{"project_id": testProjectA, "job_id": "bf-1"},
			setup: func(f *fakeRoutes) { f.on(http.MethodGet, base+"/bf-1", 200, `{"id":"bf-1"}`) }, expect: []string{"GET " + base + "/bf-1"},
		},
		{
			name: "stop_backfill", tool: "stop_backfill", features: on, args: map[string]any{"project_id": testProjectA, "job_id": "bf-1"},
			setup: func(f *fakeRoutes) { f.on(http.MethodPost, base+"/bf-1/stop", 202, `{"status":"stopping"}`) }, expect: []string{"POST " + base + "/bf-1/stop"},
		},
		{
			name: "continue_backfill", tool: "continue_backfill", features: on, args: map[string]any{"project_id": testProjectA, "job_id": "bf-1"},
			setup: func(f *fakeRoutes) { f.on(http.MethodPost, base+"/bf-1/continue", 202, `{"id":"bf-1"}`) }, expect: []string{"POST " + base + "/bf-1/continue"},
		},
	}
}
