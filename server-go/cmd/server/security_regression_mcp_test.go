package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

// EXC-730: MCP is a door into the same router, so every tool must be judged
// per caller by the route it calls. Each caller below holds a personal access
// token (the only credential /mcp takes) and calls every tool it is offered.

// mcpTool is one entry of tools/list.
type mcpTool struct {
	Name        string `json:"name"`
	InputSchema struct {
		Properties map[string]json.RawMessage `json:"properties"`
		Required   []string                   `json:"required"`
	} `json:"inputSchema"`
	Annotations struct {
		ReadOnlyHint bool `json:"readOnlyHint"`
	} `json:"annotations"`
}

// mcpPAT registers an unscoped (legacy) or narrowed personal access token for a user.
func (h *regressionHarness) mcpPAT(name, userID string, token domain.AccessToken) string {
	raw := testutil.FixtureToken(name)
	token.TokenHash = auth.HashToken(raw)
	token.UserID = userID
	register := func() {
		h.platform.Users[userID] = &domain.User{ID: userID, Role: "user", Active: true}
		copied := token
		h.platform.ByHash[token.TokenHash] = &copied
	}
	register()
	reseed := h.reseed
	h.reseed = func() { reseed(); register() }
	return raw
}

// mcpRPC sends one JSON-RPC request to /mcp and returns the HTTP status and body.
func (h *regressionHarness) mcpRPC(token, payload string) (int, string) {
	h.reseed()
	req := httptest.NewRequest(http.MethodPost, "http://control.test/mcp", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	recorder := httptest.NewRecorder()
	h.router.ServeHTTP(recorder, req)
	return recorder.Code, recorder.Body.String()
}

func (h *regressionHarness) mcpTools(t *testing.T, token string) []mcpTool {
	t.Helper()
	code, body := h.mcpRPC(token, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if code != http.StatusOK {
		t.Fatalf("tools/list answered %d %.80q", code, body)
	}
	var reply struct {
		Result struct {
			Tools []mcpTool `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(body), &reply); err != nil {
		t.Fatalf("tools/list: %v", err)
	}
	sort.Slice(reply.Result.Tools, func(i, j int) bool { return reply.Result.Tools[i].Name < reply.Result.Tools[j].Name })
	return reply.Result.Tools
}

// mcpArguments fills what a tool requires, aimed at project A.
func mcpArguments(tool mcpTool) map[string]any {
	args := map[string]any{}
	if _, ok := tool.InputSchema.Properties["project_id"]; ok {
		args["project_id"] = matrixProjectA
	}
	for _, name := range tool.InputSchema.Required {
		if _, set := args[name]; set {
			continue
		}
		var property struct {
			Type string `json:"type"`
			Enum []any  `json:"enum"`
		}
		_ = json.Unmarshal(tool.InputSchema.Properties[name], &property)
		switch {
		case len(property.Enum) > 0:
			args[name] = property.Enum[0]
		case property.Type == "integer" || property.Type == "number":
			args[name] = 1
		case property.Type == "boolean":
			args[name] = false
		case property.Type == "object":
			args[name] = map[string]any{}
		case property.Type == "array":
			args[name] = []any{}
		default:
			args[name] = "x"
		}
	}
	for name, value := range mcpValidArguments[tool.Name] {
		args[name] = value
	}
	return args
}

// mcpCall runs one tool and says whether it was refused or failed, with the text.
func (h *regressionHarness) mcpCall(t *testing.T, token string, tool mcpTool) (failed bool, text string) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "tools/call",
		"params": map[string]any{"name": tool.Name, "arguments": mcpArguments(tool)},
	})
	if err != nil {
		t.Fatal(err)
	}
	code, body := h.mcpRPC(token, string(payload))
	var reply struct {
		Error  *json.RawMessage `json:"error"`
		Result struct {
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if code != http.StatusOK || json.Unmarshal([]byte(body), &reply) != nil {
		return true, body
	}
	return reply.Error != nil || reply.Result.IsError, body
}

// toolsAimedAtAProject is every offered tool that names a project.
func toolsAimedAtAProject(tools []mcpTool) []mcpTool {
	var aimed []mcpTool
	for _, tool := range tools {
		if _, ok := tool.InputSchema.Properties["project_id"]; ok {
			aimed = append(aimed, tool)
		}
	}
	return aimed
}

// toolsNamingNoProject is every offered tool that is not aimed at a project.
func toolsNamingNoProject(tools []mcpTool) []mcpTool {
	var unaimed []mcpTool
	for _, tool := range tools {
		if _, ok := tool.InputSchema.Properties["project_id"]; !ok {
			unaimed = append(unaimed, tool)
		}
	}
	return unaimed
}

// mcpVerdict is what a tool call came to, judged by the words of the gate.
type mcpVerdict int

const (
	// verdictAnswered: the tool ran and returned a result.
	verdictAnswered mcpVerdict = iota
	// verdictRefused: a gate stopped the caller before the tool did anything.
	verdictRefused
	// verdictFailed: the tool got past the gates and failed for its own reasons
	// (an input it rejects, a backend this test install does not run).
	verdictFailed
)

// gateRefusals are the words the project gates and the MCP caller binding use
// to stop a caller. A tool failing for any other reason is not a refusal: a
// refusal test satisfied by "the sites backend is missing" proves nothing.
var gateRefusals = []string{
	"project not found (HTTP 404)",
	"insufficient project role",
	"(HTTP 403)",
	"(HTTP 401)",
	"this connection is limited to project",
	"could not check your rights on this project",
}

// hiddenAsMissing are the answers an app or site tool gives for an object it
// will not show: to a caller outside the project they are the gate's 404.
var hiddenAsMissing = []string{
	"not found: the app or build does not exist",
	"not found: the site or build does not exist",
	"not found: the app or preview does not exist",
}

func verdictOf(failed bool, text string) mcpVerdict {
	if !failed {
		return verdictAnswered
	}
	for _, words := range gateRefusals {
		if strings.Contains(text, words) {
			return verdictRefused
		}
	}
	return verdictFailed
}

func (h *regressionHarness) verdicts(t *testing.T, token string, tools []mcpTool) map[string]mcpVerdict {
	t.Helper()
	got := map[string]mcpVerdict{}
	for _, tool := range tools {
		failed, text := h.mcpCall(t, token, tool)
		got[tool.Name] = verdictOf(failed, text)
		if got[tool.Name] == verdictFailed && mentionsAny(text, hiddenAsMissing) {
			got[tool.Name] = verdictRefused
		}
	}
	return got
}

func mentionsAny(text string, phrases []string) bool {
	for _, phrase := range phrases {
		if strings.Contains(text, phrase) {
			return true
		}
	}
	return false
}

// mcpBackendMissing are the tools whose route cannot be driven to its gate for
// a caller who may read but not write, because the call first reads something
// this test install has no backend for (apps, sites, the SDK key store, the
// data plane address). The routes they call are walked, per principal, by the
// route suite; a tool leaving this list, or joining it, fails the test.
var mcpBackendMissing = map[string]string{
	"set_database_copies":    "reads the cluster first, and this install has no cluster",
	"revoke_publishable_key": "lists the SDK keys first, and the key store is not wired",
	"test_api_request":       "no data plane address is configured",
	"test_auth_flow":         "no data plane address is configured",
}

// mcpUnavailableEverywhere answer every caller the same way, before any project
// is looked at, because the test install has no data plane address.
var mcpUnavailableEverywhere = map[string]bool{"test_api_request": true, "test_auth_flow": true}

// mcpOwnerNeedsData are the tools that name an object this install has none of, so the route answers its own
// not-found to the project's owner too; the gates in front of them are walked by the route suite.
var mcpOwnerNeedsData = map[string]string{
	"get_read_replica_promotion": "the project has no read replica to promote",
}

// mcpOwnerAnswers are tools the harness can run to a real result for the
// project's owner: the control that the walk is not vacuous.
var mcpOwnerAnswers = []string{
	"delete_function", "get_metrics", "get_request_metrics", "list_alerts",
	"list_functions", "list_migrations", "list_s3_keys",
}

func requireVerdict(t *testing.T, who string, got map[string]mcpVerdict, tool string, want mcpVerdict, text string) {
	t.Helper()
	if got[tool] != want {
		t.Errorf("%s: %s came to %d, want %d (%s)", who, tool, got[tool], want, text)
	}
}

// expectRefused asserts the caller is stopped by a gate on every listed tool.
func expectRefused(t *testing.T, who string, got map[string]mcpVerdict, tools []mcpTool) {
	t.Helper()
	for _, tool := range tools {
		if mcpUnavailableEverywhere[tool.Name] {
			continue
		}
		requireVerdict(t, who, got, tool.Name, verdictRefused, "not stopped by a gate")
	}
}

func writeTools(tools []mcpTool) []mcpTool {
	var writes []mcpTool
	for _, tool := range tools {
		if !tool.Annotations.ReadOnlyHint {
			writes = append(writes, tool)
		}
	}
	return writes
}

func TestMCPToolsAreJudgedPerCaller(t *testing.T) {
	t.Parallel()
	h := newRegressionHarness(t)
	owner := h.mcpPAT("mcp-owner", policyOwnerID, domain.AccessToken{})
	tools := toolsAimedAtAProject(h.mcpTools(t, owner))
	if len(tools) < 50 {
		t.Fatalf("only %d project tools are offered; the catalogue shrank", len(tools))
	}

	ownerVerdicts := h.verdicts(t, owner, tools)
	t.Logf("cells checked: %d tools per caller", len(tools))
	t.Run("the owner gets past every gate and is answered where the install can run the tool", func(t *testing.T) {
		expectOwnerNotRefused(t, ownerVerdicts, tools)
		for _, name := range mcpOwnerAnswers {
			requireVerdict(t, "owner", ownerVerdicts, name, verdictAnswered, "the control tool did not answer")
		}
	})

	t.Run("a member of another org is refused every tool", func(t *testing.T) {
		t.Parallel()
		h := newRegressionHarness(t)
		other := h.mcpPAT("mcp-other", policyOtherOrgID, domain.AccessToken{})
		expectRefused(t, "other org", h.verdicts(t, other, tools), tools)
	})
	t.Run("a token bound to another project is refused every tool", func(t *testing.T) {
		t.Parallel()
		h := newRegressionHarness(t)
		bound := h.mcpPAT("mcp-bound", policyOwnerID, domain.AccessToken{ProjectID: matrixProjectB})
		expectRefused(t, "bound to B", h.verdicts(t, bound, tools), tools)
	})
	t.Run("a viewer is refused every write and let through the reads that members may make", func(t *testing.T) {
		t.Parallel()
		h := newRegressionHarness(t)
		viewer := h.mcpPAT("mcp-viewer", policyViewerID, domain.AccessToken{})
		got := h.verdicts(t, viewer, tools)
		for _, tool := range writeTools(tools) {
			if _, missing := mcpBackendMissing[tool.Name]; missing {
				continue
			}
			requireVerdict(t, "viewer", got, tool.Name, verdictRefused, "a write not stopped by a gate")
		}
		for _, name := range []string{"list_functions", "get_metrics", "get_request_metrics", "list_alerts", "list_s3_keys"} {
			requireVerdict(t, "viewer", got, name, verdictAnswered, "a read a member may make")
		}
	})
}

// EXC-824: a caller who may not delete is refused on the first call, so no
// confirmation token is ever minted for them.
func TestAViewerIsHandedNoConfirmationToken(t *testing.T) {
	t.Parallel()
	h := newRegressionHarness(t)
	owner := h.mcpPAT("mcp-owner", policyOwnerID, domain.AccessToken{})
	viewer := h.mcpPAT("mcp-viewer", policyViewerID, domain.AccessToken{})
	var guarded []mcpTool
	for _, tool := range toolsAimedAtAProject(h.mcpTools(t, owner)) {
		if failed, text := h.mcpCall(t, owner, tool); !failed && strings.Contains(text, "confirmationToken") {
			guarded = append(guarded, tool)
		}
	}
	if len(guarded) == 0 {
		t.Fatal("no tool asked the owner to confirm: the control is gone")
	}
	for _, tool := range guarded {
		if _, text := h.mcpCall(t, viewer, tool); strings.Contains(text, "confirmationToken") {
			t.Errorf("a viewer was handed a confirmation token by %s: %.120q", tool.Name, text)
		}
	}
}

func TestTheBackendMissingListIsStillNeeded(t *testing.T) {
	t.Parallel()
	h := newRegressionHarness(t)
	owner := h.mcpPAT("mcp-owner", policyOwnerID, domain.AccessToken{})
	tools := toolsAimedAtAProject(h.mcpTools(t, owner))
	viewer := h.mcpPAT("mcp-viewer", policyViewerID, domain.AccessToken{})
	got := h.verdicts(t, viewer, writeTools(tools))
	for name := range mcpBackendMissing {
		if got[name] == verdictRefused {
			t.Errorf("%s is refused for a viewer now: take it off mcpBackendMissing", name)
		}
	}
}

func TestAReadOnlyTokenIsOfferedNoWriteTool(t *testing.T) {
	h := newRegressionHarness(t)
	readOnly := h.mcpPAT("mcp-readonly", policyOwnerID, domain.AccessToken{Scopes: auth.ScopeRead})
	for _, tool := range h.mcpTools(t, readOnly) {
		if !tool.Annotations.ReadOnlyHint {
			t.Errorf("a read-only token is offered the write tool %s", tool.Name)
		}
	}
	payload := `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"delete_function","arguments":{"project_id":"` + matrixProjectA + `","function_id":"x"}}}`
	if _, body := h.mcpRPC(readOnly, payload); !strings.Contains(body, "unknown tool") {
		t.Errorf("a read-only token named a write tool: %.160q", body)
	}
}

func TestMCPTakesOnlyALiveUnnarrowedPersonalAccessToken(t *testing.T) {
	h := newRegressionHarness(t)
	past := time.Now().Add(-time.Hour)
	cases := map[string]struct {
		token string
		want  int
	}{
		"no credential":      {"", http.StatusUnauthorized},
		"a sign-in session":  {h.who(t, principalOwner).token, http.StatusForbidden},
		"a service token":    {h.who(t, "svcAuthToken").token, http.StatusForbidden},
		"an expired token":   {h.mcpPAT("mcp-expired", policyOwnerID, domain.AccessToken{ExpiresAt: &past}), http.StatusUnauthorized},
		"a revoked key":      {h.accessKey(t, policyOwnerID, func(k *domain.AccessToken) { k.Status = domain.TokenStatusRevoked }), http.StatusUnauthorized},
		"a token never made": {testutil.FixtureToken("mcp-unknown"), http.StatusUnauthorized},
	}
	for name, c := range cases {
		code, body := h.mcpRPC(c.token, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
		if code != c.want {
			t.Errorf("%s: /mcp answered %d %.80q, want %d", name, code, body, c.want)
		}
	}
	h.suspendAll()
	live := h.mcpPAT("mcp-suspended", policyOwnerID, domain.AccessToken{})
	h.suspendAll()
	if code, body := h.mcpRPC(live, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); code != http.StatusUnauthorized {
		t.Errorf("a suspended account: /mcp answered %d %.80q, want 401", code, body)
	}
}

// suspendAll turns every account in the fakes inactive, re-applied on each request.
func (h *regressionHarness) suspendAll() {
	reseed := h.reseed
	h.reseed = func() {
		reseed()
		for _, user := range h.platform.Users {
			user.Active = false
		}
	}
}

// The tools that name no project are walked too, so every offered tool is
// judged. The harness has no loopback to the control plane, so list_projects
// stops at a 503 here: it must still be reached by every caller and leak no
// project. What it lists per caller is pinned by the mcpserver unit tests and
// the ListInstances handler tests (provisioning_test.go).
func TestToolsThatNameNoProjectAreJudgedPerCaller(t *testing.T) {
	t.Parallel()
	h := newRegressionHarness(t)
	owner := h.mcpPAT("mcp-owner", policyOwnerID, domain.AccessToken{})
	all := h.mcpTools(t, owner)
	unaimed := toolsNamingNoProject(all)
	if len(unaimed)+len(toolsAimedAtAProject(all)) != len(all) || len(unaimed) < 2 {
		t.Fatalf("the project split lost tools: %d unaimed of %d", len(unaimed), len(all))
	}
	callers := map[string]string{
		"owner":      owner,
		"other org":  h.mcpPAT("mcp-other", policyOtherOrgID, domain.AccessToken{}),
		"bound to B": h.mcpPAT("mcp-bound", policyOwnerID, domain.AccessToken{ProjectID: matrixProjectB}),
		"viewer":     h.mcpPAT("mcp-viewer", policyViewerID, domain.AccessToken{}),
	}
	for _, tool := range unaimed {
		for who, token := range callers {
			failed, text := h.mcpCall(t, token, tool)
			checkProjectlessAnswer(t, who, tool.Name, failed, text)
		}
	}
}

// checkProjectlessAnswer judges one call of a tool that names no project.
func checkProjectlessAnswer(t *testing.T, who, tool string, failed bool, text string) {
	t.Helper()
	if strings.Contains(text, matrixProjectA) {
		t.Errorf("%s: %s names project A: %.160q", who, tool, text)
	}
	if tool == "get_dockerfile_template" && failed {
		t.Errorf("%s: get_dockerfile_template was refused: %.120q", who, text)
	}
	if tool == "list_projects" && verdictOf(failed, text) == verdictRefused {
		t.Errorf("%s: list_projects was stopped by a project gate: %.120q", who, text)
	}
}

// expectOwnerNotRefused fails for every tool the project's owner is refused, apart from those that need data the
// test does not seed.
func expectOwnerNotRefused(t *testing.T, verdicts map[string]mcpVerdict, tools []mcpTool) {
	t.Helper()
	for _, tool := range tools {
		if verdicts[tool.Name] != verdictRefused {
			continue
		}
		if _, noData := mcpOwnerNeedsData[tool.Name]; noData {
			continue
		}
		t.Errorf("the project's owner is refused %s", tool.Name)
	}
}
