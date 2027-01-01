package mcpserver

import (
	"net/http"
	"strings"
	"testing"
)

func TestUpdateAppSendsThePreDeployCommandAndTimeouts(t *testing.T) {
	routes := newFakeRoutes()
	routes.on(http.MethodGet, projectsA+"/apps/web/", 200, storedWeb)
	routes.on(http.MethodPatch, projectsA+"/apps/web/", 200, `{"id":"web","version":8}`)
	updateSession(t, routes)(map[string]any{
		"pre_deploy_command": []string{"npm", "run", "migrate"}, "pre_deploy_timeout_seconds": 120, "deploy_timeout_seconds": 600,
	})
	if got := routes.calls[1].Body; got != `{"deployTimeoutSeconds":600,"preDeployCommand":["npm","run","migrate"],"preDeployTimeoutSeconds":120}` {
		t.Fatalf("patch body = %s", got)
	}
}

func TestUpdateAppCanClearThePreDeployCommand(t *testing.T) {
	routes := newFakeRoutes()
	routes.on(http.MethodGet, projectsA+"/apps/web/", 200, storedWeb)
	routes.on(http.MethodPatch, projectsA+"/apps/web/", 200, `{"id":"web","version":8}`)
	updateSession(t, routes)(map[string]any{"pre_deploy_command": []string{}})
	if got := routes.calls[1].Body; got != `{"preDeployCommand":[]}` {
		t.Fatalf("an empty list clears the command, body = %s", got)
	}
}

func TestDeployStatusExplainsAFailedPreDeployCommand(t *testing.T) {
	out := statusSession(t, `{"id":"web","status":"ACTIVE"}`, `[{"id":"d1","status":"failed","failureReason":"the pre-deploy command failed (exit code 3)",`+
		`"spec":{"report":{"stage":"pre-deploy","preDeploy":{"status":"failed","exitCode":3,"output":"boom"},`+
		`"rollback":{"outcome":"nothing-switched","detail":"nothing was switched"}}}}]`, nil)
	if out["state"] != "failed" || out["failedStage"] != "pre-deploy" {
		t.Fatalf("out = %v", out)
	}
	pre, _ := out["preDeploy"].(map[string]any)
	if pre["output"] != "boom" {
		t.Errorf("the command's output must reach the agent: %v", out["preDeploy"])
	}
	if hint, _ := out["failureHint"].(string); !strings.Contains(hint, "nothing was switched") {
		t.Errorf("hint %q", hint)
	}
}

func TestDeployStatusExplainsAnUnhealthyRolloutAndWhatBecameOfThePreviousDeploy(t *testing.T) {
	out := statusSession(t, `{"id":"web","status":"ACTIVE"}`, `[{"id":"d2","status":"failed","failureReason":"did not become ready",`+
		`"spec":{"report":{"stage":"rollout","logTail":"panic: no database","rollback":{"outcome":"previous-kept","detail":"Revision 4 kept serving."}}}}]`, nil)
	if out["failedStage"] != "rollout" || out["logTail"] != "panic: no database" {
		t.Fatalf("out = %v", out)
	}
	rollback, _ := out["rollback"].(map[string]any)
	if rollback["outcome"] != "previous-kept" {
		t.Errorf("rollback %v", out["rollback"])
	}
}

func TestCreateAppSendsThePreDeployCommandAndTimeouts(t *testing.T) {
	routes := newFakeRoutes()
	routes.on(http.MethodPost, projectsA+"/apps/", 201, `{"id":"app-1","name":"web","status":"PROVISIONING"}`)
	cs := session(t, routes, &recordingAudit{}, writeCaller())
	callTool(t, cs, "create_app", map[string]any{"project_id": testProjectA, "name": "web", "image": "ghcr.io/a/web:1",
		"pre_deploy_command": []string{"npm", "run", "migrate"}, "pre_deploy_timeout_seconds": 120, "deploy_timeout_seconds": 600})
	body := routes.calls[0].Body
	for _, want := range []string{`"preDeployCommand":["npm","run","migrate"]`, `"preDeployTimeoutSeconds":120`, `"deployTimeoutSeconds":600`} {
		if !strings.Contains(body, want) {
			t.Errorf("create body %s lacks %s", body, want)
		}
	}
}

func TestCreateAppWithoutAPolicySendsNone(t *testing.T) {
	routes := newFakeRoutes()
	routes.on(http.MethodPost, projectsA+"/apps/", 201, `{"id":"app-1","name":"web","status":"PROVISIONING"}`)
	createWeb(t, routes)
	if body := routes.calls[0].Body; strings.Contains(body, "preDeploy") || strings.Contains(body, "deployTimeout") {
		t.Errorf("a create that names no policy must send none: %s", body)
	}
}

func TestDeployStatusTellsAnAgentHowLongADiskAppStoodStill(t *testing.T) {
	out := statusSession(t, `{"id":"web","status":"ACTIVE"}`, `[{"id":"d3","status":"succeeded","spec":{"report":{"switch":{"gapMillis":4200}}}}]`, nil)
	gap, _ := out["switch"].(map[string]any)
	if gap == nil || gap["gapMillis"] != float64(4200) {
		t.Fatalf("out = %v", out)
	}
}

func TestDeployStatus_SaysWhenNothingAnswersOnThePort(t *testing.T) {
	for _, status := range []string{"rolling", "succeeded"} {
		out := statusSession(t, `{"id":"web","status":"ACTIVE"}`,
			`[{"id":"d3","status":"`+status+`","spec":{"report":{"portNotice":{"port":8080,"imagePorts":[80],"message":"Nothing answers on port 8080."}}}}]`, nil)
		notice, _ := out["portNotice"].(map[string]any)
		if shown := notice["message"] == "Nothing answers on port 8080."; shown != (status == "rolling") {
			t.Errorf("%s: port notice %v", status, out["portNotice"])
		}
	}
}

func TestDeployStatus_SaysThatAPauseEndedTheDeploy(t *testing.T) {
	out := statusSession(t, `{"id":"web","status":"ACTIVE"}`, `[{"id":"d3","status":"aborted","spec":{"endedBy":"pause"}}]`, nil)
	if next, _ := out["next"].(string); !strings.Contains(next, "paused before this deploy was finished") {
		t.Errorf("out = %v", out)
	}
}
