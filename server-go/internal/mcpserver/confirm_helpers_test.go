package mcpserver

import (
	"net/http"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// callConfirmed is callTool for a tool that asks twice (EXC-824): when the first
// call answers with a token, the same call is made again with it. Only the
// requests of the call that went through stay in routes.calls.
func callConfirmed(t *testing.T, cs *mcp.ClientSession, routes *fakeRoutes, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	if routes != nil {
		routes.fillMissing(name)
	}
	first := callTool(t, cs, name, args)
	asked, _ := first.StructuredContent.(map[string]any)
	token, _ := asked["confirmationToken"].(string)
	if first.IsError || token == "" {
		return first
	}
	if routes != nil {
		routes.mu.Lock()
		routes.calls = nil
		routes.mu.Unlock()
	}
	again := map[string]any{"confirmation_token": token}
	for key, value := range args {
		again[key] = value
	}
	return callTool(t, cs, name, again)
}

// fillMissing gives the guard what it reads before a destructive tool deletes: the caller's
// rights and the target's description, wherever the case did not set them itself.
func (f *fakeRoutes) fillMissing(tool string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	standard := newFakeRoutes()
	standard.on(http.MethodGet, projectsA+"/access/", http.StatusOK, rightsOf(true, true))
	for _, c := range destructiveCases() {
		if c.tool == tool {
			c.setup(standard)
		}
	}
	for key, reply := range standard.replies {
		if _, set := f.replies[key]; !set {
			f.replies[key] = reply
		}
	}
}

// run makes the case's call: the confirmed one, or only the first, which asks and changes nothing, for asksOnly.
func (tc routeCase) run(t *testing.T, cs *mcp.ClientSession, routes *fakeRoutes) *mcp.CallToolResult {
	t.Helper()
	if tc.asksOnly {
		return callTool(t, cs, tc.tool, tc.args)
	}
	return callConfirmed(t, cs, routes, tc.tool, tc.args)
}
