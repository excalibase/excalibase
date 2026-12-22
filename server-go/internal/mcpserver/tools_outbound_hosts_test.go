package mcpserver

import (
	"net/http"
	"strings"
	"testing"
)

// MC5 (EXC-1069): the server stores a host with its port (api.example.org:443), so a host removed as typed leaves
// the list as it is stored, whether the stored entry has the port or is an older one without it.
func TestRemovingAnOutboundHostWithoutItsPortRemovesIt(t *testing.T) {
	routes := newFakeRoutes()
	egress := projectsA + "/functions/egress"
	routes.on(http.MethodGet, egress, 200, `{"allowedHosts":["api.example.org:443","other.example.org:8443","legacy.example.org","keep.example.org:443"]}`)
	routes.on(http.MethodPut, egress, 200, `{"allowedHosts":["keep.example.org:443"]}`)
	settings := testSettings
	settings.Offered = func(string) bool { return true }
	cs := sessionWith(t, routes, &recordingAudit{}, writeCaller(), settings)

	structured(t, callTool(t, cs, "set_function_outbound_hosts", map[string]any{
		"project_id": testProjectA,
		"remove":     []string{"api.example.org", "other.example.org:8443", "legacy.example.org"},
	}))

	var put string
	for _, call := range routes.calls {
		if call.Method == http.MethodPut && strings.HasSuffix(call.Path, "/functions/egress") {
			put = call.Body
		}
	}
	if put != `{"allowedHosts":["keep.example.org:443"]}` {
		t.Fatalf("the hosts removed as typed stayed: %s", put)
	}
}
