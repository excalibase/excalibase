package mcpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestUpdateAppSendsTheDeployStrategyAndStandby(t *testing.T) {
	routes := newFakeRoutes()
	routes.on(http.MethodGet, projectsA+"/apps/web/", 200, storedWeb)
	routes.on(http.MethodPatch, projectsA+"/apps/web/", 200, `{"id":"web","version":8}`)
	updateSession(t, routes)(map[string]any{"deploy_strategy": "blue-green", "standby_minutes": 20})
	if got := routes.calls[1].Body; got != `{"deployStrategy":"blue-green","standbyMinutes":20}` {
		t.Fatalf("patch body = %s", got)
	}
}

func TestUpdateAppCanReturnToRollingAndResetTheStandby(t *testing.T) {
	routes := newFakeRoutes()
	routes.on(http.MethodGet, projectsA+"/apps/web/", 200, storedWeb)
	routes.on(http.MethodPatch, projectsA+"/apps/web/", 200, `{"id":"web","version":8}`)
	updateSession(t, routes)(map[string]any{"deploy_strategy": "rolling", "standby_minutes": 0})
	if got := routes.calls[1].Body; got != `{"deployStrategy":"rolling","standbyMinutes":0}` {
		t.Fatalf("patch body = %s", got)
	}
}

func TestCreateAppSendsTheDeployStrategy(t *testing.T) {
	routes := newFakeRoutes()
	routes.on(http.MethodPost, projectsA+"/apps/", 201, `{"id":"app-1","name":"web","status":"PROVISIONING"}`)
	cs := session(t, routes, &recordingAudit{}, writeCaller())
	callTool(t, cs, "create_app", map[string]any{"project_id": testProjectA, "name": "web", "image": "ghcr.io/a/web:1",
		"deploy_strategy": "blue-green", "standby_minutes": 10})
	body := routes.calls[0].Body
	for _, want := range []string{`"deployStrategy":"blue-green"`, `"standbyMinutes":10`} {
		if !strings.Contains(body, want) {
			t.Errorf("create body %s lacks %s", body, want)
		}
	}
}

func TestDeployStatusTellsAnAgentHowTheDeployReachedTraffic(t *testing.T) {
	out := statusSession(t, `{"id":"web","status":"ACTIVE"}`, `[{"id":"d4","status":"succeeded","spec":{"report":{"strategy":{"kind":"blue-green","phase":"standby","standbyUntil":"2026-12-06T10:15:00Z"}}}}]`, nil)
	strategy, _ := out["strategy"].(map[string]any)
	if strategy["kind"] != "blue-green" || strategy["phase"] != "standby" || strategy["standbyUntil"] == nil {
		t.Fatalf("strategy = %v", out["strategy"])
	}
}

func TestDeployStatusSaysWhyAStrategyDeployRolledAndOnAFailure(t *testing.T) {
	out := statusSession(t, `{"id":"web","status":"ACTIVE"}`, `[{"id":"d5","status":"failed","failureReason":"did not become ready","spec":{"report":{"stage":"rollout","strategy":{"kind":"blue-green","phase":"aborted"},"rollback":{"outcome":"previous-kept","detail":"kept"}}}}]`, nil)
	strategy, _ := out["strategy"].(map[string]any)
	if strategy["phase"] != "aborted" {
		t.Fatalf("strategy = %v", out["strategy"])
	}
	out = statusSession(t, `{"id":"web","status":"ACTIVE"}`, `[{"id":"d6","status":"succeeded","spec":{"report":{"strategy":{"kind":"rolling","unavailable":"strategy-unavailable: shape-differs"}}}}]`, nil)
	strategy, _ = out["strategy"].(map[string]any)
	if strategy["unavailable"] != "strategy-unavailable: shape-differs" {
		t.Fatalf("strategy = %v", out["strategy"])
	}
}

func TestTheDeployStrategyIsAnEnumOnBothTools(t *testing.T) {
	cs := session(t, newFakeRoutes(), &recordingAudit{}, writeCaller())
	listed, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, tool := range listed.Tools {
		if tool.Name != "create_app" && tool.Name != "update_app" {
			continue
		}
		raw, _ := json.Marshal(tool.InputSchema)
		var schema struct {
			Properties map[string]struct {
				Enum []any `json:"enum"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatal(err)
		}
		if got := schema.Properties["deploy_strategy"].Enum; len(got) != 4 {
			t.Errorf("%s: deploy_strategy enum %v, want rolling, blue-green, canary and empty", tool.Name, got)
		}
		seen++
	}
	if seen != 2 {
		t.Fatalf("found %d of the 2 tools", seen)
	}
}

// The warm copies of a blue-green switch are billed where usage is metered (EXC-918): no tool may still
// say the charge is to come.
func TestTheWarmCopiesAreSaidToBeBilledWhereUsageIsMetered(t *testing.T) {
	cs := session(t, newFakeRoutes(), &recordingAudit{}, writeCaller())
	listed, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	said := 0
	for _, tool := range listed.Tools {
		raw, _ := json.Marshal(tool.InputSchema)
		if strings.Contains(string(raw), "surge billing") {
			t.Errorf("%s still says the charge is to come", tool.Name)
		}
		if strings.Contains(string(raw), "where usage is metered the warm copies are billed") {
			said++
		}
	}
	if said == 0 {
		t.Error("no tool says what the warm copies cost")
	}
}

func TestUpdateAppSendsTheCanaryShareAndHold(t *testing.T) {
	routes := newFakeRoutes()
	routes.on(http.MethodGet, projectsA+"/apps/web/", 200, storedWeb)
	routes.on(http.MethodPatch, projectsA+"/apps/web/", 200, `{"id":"web","version":8}`)
	updateSession(t, routes)(map[string]any{"deploy_strategy": "canary", "canary_percent": 25, "canary_hold_minutes": 45})
	if got := routes.calls[1].Body; got != `{"canaryHoldMinutes":45,"canaryPercent":25,"deployStrategy":"canary"}` {
		t.Fatalf("patch body = %s", got)
	}
}

func TestCreateAppSendsTheCanaryShareAndHold(t *testing.T) {
	routes := newFakeRoutes()
	routes.on(http.MethodPost, projectsA+"/apps/", 201, `{"id":"app-1","name":"web","status":"PROVISIONING"}`)
	cs := session(t, routes, &recordingAudit{}, writeCaller())
	callTool(t, cs, "create_app", map[string]any{"project_id": testProjectA, "name": "web", "image": "ghcr.io/a/web:1",
		"deploy_strategy": "canary", "canary_percent": 25, "canary_hold_minutes": 45})
	body := routes.calls[0].Body
	for _, want := range []string{`"deployStrategy":"canary"`, `"canaryPercent":25`, `"canaryHoldMinutes":45`} {
		if !strings.Contains(body, want) {
			t.Errorf("create body %s lacks %s", body, want)
		}
	}
}

func TestDeployStatusTellsAnAgentACanaryWaitsForAPromoteOrAnAbort(t *testing.T) {
	out := statusSession(t, `{"id":"web","status":"ACTIVE"}`, `[{"id":"d7","status":"canary","spec":{"report":{"strategy":{"kind":"canary","phase":"canary","canaryPercent":25,"canaryCopies":1,"canaryUntil":"2026-12-06T10:30:00Z"}}}}]`, nil)
	if out["state"] != "canary" {
		t.Fatalf("state = %v", out["state"])
	}
	strategy, _ := out["strategy"].(map[string]any)
	if strategy["canaryPercent"] != float64(25) || strategy["canaryUntil"] == nil {
		t.Errorf("strategy = %v", strategy)
	}
	if next, _ := out["next"].(string); !strings.Contains(next, "promote_deploy") || !strings.Contains(next, "abort_deploy") {
		t.Errorf("next = %v: an agent must be told what ends a canary", out["next"])
	}
}

func TestDeployStatus_SaysACanaryIsBeingPromoted(t *testing.T) {
	out := statusSession(t, `{"id":"web","status":"ACTIVE"}`, `[{"id":"d7","status":"canary","spec":{"report":{"strategy":{"kind":"canary","phase":"promoting"}}}}]`, nil)
	if out["state"] != "promoting" {
		t.Errorf("state %v", out["state"])
	}
}
