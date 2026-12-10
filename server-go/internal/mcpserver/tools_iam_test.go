package mcpserver

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/features"
)

const (
	iamOrgA     = "org-a"
	iamBaseA    = "/api/orgs/" + iamOrgA + "/iam"
	iamAccountA = "sa-abc"
	iamKeyID    = "EXSKabcdefghijklmnop"
)

var iamReadTools = map[string]map[string]any{
	"list_iam_policies":             {"org_id": iamOrgA},
	"get_iam_policy":                {"org_id": iamOrgA, "policy_id": "pol-1"},
	"list_service_accounts":         {"org_id": iamOrgA},
	"list_service_account_keys":     {"org_id": iamOrgA, "account_id": iamAccountA},
	"list_service_account_policies": {"org_id": iamOrgA, "account_id": iamAccountA},
}

// iamWriteCalls is every change tool, its arguments, and the one request that makes the change.
var iamWriteCalls = []struct {
	tool    string
	args    map[string]any
	request string
}{
	{"create_iam_policy", map[string]any{"org_id": iamOrgA, "name": "p", "document": map[string]any{"version": 1, "statements": []any{}}}, "POST " + iamBaseA + "/policies/"},
	{"edit_iam_policy", map[string]any{"org_id": iamOrgA, "policy_id": "pol-1", "document": map[string]any{"version": 1, "statements": []any{}}}, "PUT " + iamBaseA + "/policies/pol-1"},
	{"delete_iam_policy", map[string]any{"org_id": iamOrgA, "policy_id": "pol-1"}, "DELETE " + iamBaseA + "/policies/pol-1"},
	{"create_service_account", map[string]any{"org_id": iamOrgA, "name": "deployer"}, "POST " + iamBaseA + "/service-accounts/"},
	{"delete_service_account", map[string]any{"org_id": iamOrgA, "account_id": iamAccountA}, "DELETE " + iamBaseA + "/service-accounts/" + iamAccountA},
	{"disable_service_account", map[string]any{"org_id": iamOrgA, "account_id": iamAccountA}, "POST " + iamBaseA + "/service-accounts/" + iamAccountA + "/disable"},
	{"enable_service_account", map[string]any{"org_id": iamOrgA, "account_id": iamAccountA}, "POST " + iamBaseA + "/service-accounts/" + iamAccountA + "/enable"},
	{"create_service_account_key", map[string]any{"org_id": iamOrgA, "account_id": iamAccountA}, "POST " + iamBaseA + "/service-accounts/" + iamAccountA + "/keys/"},
	{"revoke_service_account_key", map[string]any{"org_id": iamOrgA, "account_id": iamAccountA, "key_id": iamKeyID}, "DELETE " + iamBaseA + "/service-accounts/" + iamAccountA + "/keys/" + iamKeyID},
	{"attach_service_account_policy", map[string]any{"org_id": iamOrgA, "account_id": iamAccountA, "policy": "ViewerAccess", "scope": "*"}, "POST " + iamBaseA + "/service-accounts/" + iamAccountA + "/policies/"},
	{"detach_service_account_policy", map[string]any{"org_id": iamOrgA, "account_id": iamAccountA, "policy": "ViewerAccess", "scope": "*"}, "DELETE " + iamBaseA + "/service-accounts/" + iamAccountA + "/policies/ViewerAccess?scope=%2A"},
}

func iamSettings() Settings {
	settings := testSettings
	settings.Features = features.NewStatic(features.IAM)
	return settings
}

func iamRoutes() *fakeRoutes {
	routes := newFakeRoutes()
	for _, call := range iamWriteCalls {
		method, path, _ := strings.Cut(call.request, " ")
		path, _, _ = strings.Cut(path, "?")
		routes.on(method, path, http.StatusNoContent, ``)
	}
	routes.on(http.MethodPost, iamBaseA+"/service-accounts/"+iamAccountA+"/keys/", 201,
		`{"keyId":"`+iamKeyID+`","secret":"`+iamKeyID+`.fake-secret-value"}`)
	return routes
}

func TestIAMToolsAreOfferedOnlyWhileTheFlagIsOn(t *testing.T) {
	names := map[string]bool{}
	for name := range iamReadTools {
		names[name] = true
	}
	for _, call := range iamWriteCalls {
		names[call.tool] = true
	}
	for name, wantOffered := range map[string]bool{"off": false, "on": true} {
		settings := testSettings
		if wantOffered {
			settings = iamSettings()
		}
		cs := sessionWith(t, newFakeRoutes(), &recordingAudit{}, writeCaller(), settings)
		listed, err := cs.ListTools(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		offered := map[string]bool{}
		for _, one := range listed.Tools {
			offered[one.Name] = true
		}
		for tool := range names {
			if offered[tool] != wantOffered {
				t.Errorf("flag %s: %s offered = %v", name, tool, offered[tool])
			}
		}
	}
}

func TestAReadOnlyConnectionSeesNoIAMChangeTool(t *testing.T) {
	cs := sessionWith(t, newFakeRoutes(), &recordingAudit{}, readOnlyCaller(), iamSettings())
	listed, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, one := range listed.Tools {
		for _, call := range iamWriteCalls {
			if one.Name == call.tool {
				t.Errorf("a read-only connection is offered %s", one.Name)
			}
		}
	}
}

// The first call of every change changes nothing; only the call that brings its token does.
func TestEveryIAMChangeNeedsConfirmation(t *testing.T) {
	for _, call := range iamWriteCalls {
		t.Run(call.tool, func(t *testing.T) { checkAsksTwice(t, call.tool, call.args, call.request) })
	}
}

func checkAsksTwice(t *testing.T, tool string, args map[string]any, request string) {
	t.Helper()
	routes := iamRoutes()
	cs := sessionWith(t, routes, &recordingAudit{}, writeCaller(), iamSettings())
	first := structured(t, callTool(t, cs, tool, args))
	token, _ := first["confirmationToken"].(string)
	if first["confirmationRequired"] != true || first["nothingChanged"] != true || token == "" {
		t.Fatalf("the first call did not ask: %v", first)
	}
	if len(routes.calls) != 0 {
		t.Fatalf("the first call reached the routes: %v", routes.calls)
	}
	withToken := map[string]any{"confirmation_token": token}
	for key, value := range args {
		withToken[key] = value
	}
	structured(t, callTool(t, cs, tool, withToken))
	if len(routes.calls) != 1 || callKey(routes.calls[0]) != request {
		t.Fatalf("the second call made %v, want %s", routes.calls, request)
	}
	if !callTool(t, cs, tool, withToken).IsError {
		t.Fatalf("a spent token was accepted again")
	}
}

func TestAnIAMTokenIsGoodForItsOwnTargetOnly(t *testing.T) {
	routes := iamRoutes()
	cs := sessionWith(t, routes, &recordingAudit{}, writeCaller(), iamSettings())
	args := map[string]any{"org_id": iamOrgA, "account_id": iamAccountA}
	token, _ := structured(t, callTool(t, cs, "delete_service_account", args))["confirmationToken"].(string)
	other := map[string]any{"org_id": iamOrgA, "account_id": "sa-other", "confirmation_token": token}
	if !callTool(t, cs, "delete_service_account", other).IsError {
		t.Fatal("a token for one account deleted another")
	}
	if len(routes.calls) != 0 {
		t.Fatalf("a wrong token reached the routes: %v", routes.calls)
	}
}

func TestAProjectBoundConnectionCannotChangeOrganizationAccess(t *testing.T) {
	caller := writeCaller()
	caller.Project = testProjectA
	routes := iamRoutes()
	cs := sessionWith(t, routes, &recordingAudit{}, caller, iamSettings())
	for _, call := range iamWriteCalls {
		if !callTool(t, cs, call.tool, call.args).IsError {
			t.Errorf("%s was allowed on a connection limited to a project", call.tool)
		}
	}
	if len(routes.calls) != 0 {
		t.Fatalf("routes were reached: %v", routes.calls)
	}
}

func TestIAMReadsGoToTheirRoutes(t *testing.T) {
	wants := map[string]string{
		"list_iam_policies":             "GET " + iamBaseA + "/policies/",
		"get_iam_policy":                "GET " + iamBaseA + "/policies/pol-1",
		"list_service_accounts":         "GET " + iamBaseA + "/service-accounts/",
		"list_service_account_keys":     "GET " + iamBaseA + "/service-accounts/" + iamAccountA + "/keys/",
		"list_service_account_policies": "GET " + iamBaseA + "/service-accounts/" + iamAccountA + "/policies/",
	}
	for name, args := range iamReadTools {
		routes := newFakeRoutes()
		method, path, _ := strings.Cut(wants[name], " ")
		routes.on(method, path, 200, `{}`)
		cs := sessionWith(t, routes, &recordingAudit{}, writeCaller(), iamSettings())
		structured(t, callTool(t, cs, name, args))
		if len(routes.calls) != 1 || callKey(routes.calls[0]) != wants[name] {
			t.Errorf("%s made %v, want %s", name, routes.calls, wants[name])
		}
	}
}

// The secret of a new key is in the answer to the call that makes it, and in no audit entry.
func TestAKeySecretIsNeverAuditedOrAskedTwice(t *testing.T) {
	audit := &recordingAudit{}
	cs := sessionWith(t, iamRoutes(), audit, writeCaller(), iamSettings())
	args := map[string]any{"org_id": iamOrgA, "account_id": iamAccountA}
	token, _ := structured(t, callTool(t, cs, "create_service_account_key", args))["confirmationToken"].(string)
	args["confirmation_token"] = token
	made := callTool(t, cs, "create_service_account_key", args)
	if !strings.Contains(resultText(made), "fake-secret-value") {
		t.Fatalf("the call that makes the key does not return the secret: %s", resultText(made))
	}
	if len(audit.entries) == 0 {
		t.Fatal("nothing was audited")
	}
	for _, entry := range audit.entries {
		if strings.Contains(entry.Details+entry.ResourceID, "fake-secret-value") || strings.Contains(entry.Details, token) {
			t.Errorf("an audit entry holds a secret or a token: %+v", entry)
		}
	}
}

// iamRouteCases is each tool's first call: a read goes to its route, and a change asks without reaching one.
func iamRouteCases() []routeCase {
	var cases []routeCase
	on := []features.Feature{features.IAM}
	for name, args := range iamReadTools {
		path := map[string]string{
			"list_iam_policies":             iamBaseA + "/policies/",
			"get_iam_policy":                iamBaseA + "/policies/pol-1",
			"list_service_accounts":         iamBaseA + "/service-accounts/",
			"list_service_account_keys":     iamBaseA + "/service-accounts/" + iamAccountA + "/keys/",
			"list_service_account_policies": iamBaseA + "/service-accounts/" + iamAccountA + "/policies/",
		}[name]
		cases = append(cases, routeCase{name: name, tool: name, args: args, features: on,
			setup:  func(f *fakeRoutes) { f.on(http.MethodGet, path, 200, `{}`) },
			expect: []string{"GET " + path}})
	}
	for _, call := range iamWriteCalls {
		cases = append(cases, routeCase{name: call.tool + " asks first", tool: call.tool, args: call.args, features: on, expect: []string{}, asksOnly: true})
	}
	return cases
}

// A token covers the change that was shown: the same tool and target with other arguments is not that change.
func TestAnIAMTokenIsGoodForTheExactChangeShown(t *testing.T) {
	wide := map[string]any{"version": 1, "statements": []any{map[string]any{"effect": "allow", "actions": []any{"app:Deploy"}, "resources": []any{"*"}}}}
	changed := []struct {
		tool  string
		first map[string]any
		then  map[string]any
	}{
		{"create_iam_policy", map[string]any{"org_id": iamOrgA, "name": "p", "document": map[string]any{"version": 1, "statements": []any{}}},
			map[string]any{"org_id": iamOrgA, "name": "p", "document": wide}},
		{"edit_iam_policy", map[string]any{"org_id": iamOrgA, "policy_id": "pol-1", "document": map[string]any{"version": 1, "statements": []any{}}},
			map[string]any{"org_id": iamOrgA, "policy_id": "pol-1", "document": wide}},
		{"create_service_account_key", map[string]any{"org_id": iamOrgA, "account_id": iamAccountA, "name": "ci", "expires_in_days": 30},
			map[string]any{"org_id": iamOrgA, "account_id": iamAccountA, "name": "ci", "expires_in_days": 365}},
		{"create_service_account_key", map[string]any{"org_id": iamOrgA, "account_id": iamAccountA, "name": "ci"},
			map[string]any{"org_id": iamOrgA, "account_id": iamAccountA, "name": "other"}},
	}
	for _, one := range changed {
		routes := iamRoutes()
		cs := sessionWith(t, routes, &recordingAudit{}, writeCaller(), iamSettings())
		token, _ := structured(t, callTool(t, cs, one.tool, one.first))["confirmationToken"].(string)
		one.then["confirmation_token"] = token
		if !callTool(t, cs, one.tool, one.then).IsError {
			t.Errorf("%s: a token for one change was accepted for another", one.tool)
		}
		if len(routes.calls) != 0 {
			t.Errorf("%s: the other change reached the routes: %v", one.tool, routes.calls)
		}
	}
}
