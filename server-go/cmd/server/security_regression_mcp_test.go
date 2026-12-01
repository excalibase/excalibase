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

// succeeded counts the tools a caller got an answer from, so a refusal test
// is never satisfied by tools that fail for every caller.
func (h *regressionHarness) succeeded(t *testing.T, token string, tools []mcpTool) map[string]bool {
	t.Helper()
	ok := map[string]bool{}
	for _, tool := range tools {
		if failed, _ := h.mcpCall(t, token, tool); !failed {
			ok[tool.Name] = true
		}
	}
	return ok
}

// expectEveryToolRefused asserts each project tool fails for the caller.
func (h *regressionHarness) expectEveryToolRefused(t *testing.T, who, token string, tools []mcpTool) {
	t.Helper()
	for _, tool := range tools {
		if failed, text := h.mcpCall(t, token, tool); !failed {
			t.Errorf("%s: tool %s on project A answered %.120q", who, tool.Name, text)
		}
	}
}

func TestMCPToolsAreJudgedPerCaller(t *testing.T) {
	h := newRegressionHarness(t)
	owner := h.mcpPAT("mcp-owner", policyOwnerID, domain.AccessToken{})
	tools := toolsAimedAtAProject(h.mcpTools(t, owner))
	if len(tools) < 50 {
		t.Fatalf("only %d project tools are offered; the catalogue shrank", len(tools))
	}
	reached := h.succeeded(t, owner, tools)
	if len(reached) < 5 || !reached["delete_function"] {
		t.Fatalf("the project's owner got an answer from only %d tools: the walk proves nothing", len(reached))
	}

	t.Run("a member of another org", func(t *testing.T) {
		h.expectEveryToolRefused(t, "other org", h.mcpPAT("mcp-other", policyOtherOrgID, domain.AccessToken{}), tools)
	})
	t.Run("a token bound to another project", func(t *testing.T) {
		bound := h.mcpPAT("mcp-bound", policyOwnerID, domain.AccessToken{ProjectID: matrixProjectB})
		h.expectEveryToolRefused(t, "bound to B", bound, tools)
	})
	t.Run("a viewer cannot change anything", func(t *testing.T) {
		viewer := h.mcpPAT("mcp-viewer", policyViewerID, domain.AccessToken{})
		var writes []mcpTool
		for _, tool := range tools {
			if !tool.Annotations.ReadOnlyHint {
				writes = append(writes, tool)
			}
		}
		h.expectEveryToolRefused(t, "viewer", viewer, writes)
	})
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
