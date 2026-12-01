package mcpserver

import (
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	boundProject = "proj-b"
	otherProject = "proj-a"
)

// pathRecorder answers every route 200 with an empty object, so no route gate
// stands between a tool and its call: only the connection's own project
// binding can keep a tool off another project.
type pathRecorder struct {
	mu    sync.Mutex
	paths []string
}

func (p *pathRecorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	p.paths = append(p.paths, r.URL.Path)
	p.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{}`))
}

func (p *pathRecorder) reaching(project string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	hits := 0
	for _, path := range p.paths {
		if strings.Contains(path, "/"+project+"/") || strings.HasSuffix(path, "/"+project) {
			hits++
		}
	}
	return hits
}

// requiredArguments fills what a tool requires so it gets past input checks.
func requiredArguments(schema, properties map[string]any, project string) map[string]any {
	args := map[string]any{"project_id": project}
	required, _ := schema["required"].([]any)
	for _, entry := range required {
		name, _ := entry.(string)
		property, _ := properties[name].(map[string]any)
		switch kind, _ := property["type"].(string); kind {
		case "integer", "number":
			args[name] = 1
		case "boolean":
			args[name] = false
		case "object":
			args[name] = map[string]any{}
		case "array":
			args[name] = []any{}
		default:
			if _, set := args[name]; !set {
				args[name] = "x"
			}
		}
	}
	return args
}

// callEveryProjectTool calls each tool that names a project, aimed at project.
func callEveryProjectTool(t *testing.T, cs *mcp.ClientSession, project string) (refused int) {
	t.Helper()
	listed, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	for _, tool := range listed.Tools {
		schema, ok := tool.InputSchema.(map[string]any)
		if !ok {
			continue
		}
		properties, _ := schema["properties"].(map[string]any)
		if _, names := properties["project_id"]; !names {
			continue
		}
		res := callTool(t, cs, tool.Name, requiredArguments(schema, properties, project))
		if res.IsError && strings.Contains(resultText(res), "this connection is limited to project "+boundProject) {
			refused++
		}
	}
	return refused
}

func TestABoundConnectionRefusesAnotherProjectBeforeAnyRoute(t *testing.T) {
	routes := &pathRecorder{}
	caller := writeCaller()
	caller.Project = boundProject
	cs := session(t, routes, &recordingAudit{}, caller)

	refused := callEveryProjectTool(t, cs, otherProject)

	if refused < 40 {
		t.Fatalf("only %d tools refused a project the connection is not bound to", refused)
	}
	if hits := routes.reaching(otherProject); hits != 0 {
		t.Errorf("%d routes of %s were called through a connection bound to %s", hits, otherProject, boundProject)
	}
}

func TestABoundConnectionStillReachesItsOwnProject(t *testing.T) {
	routes := &pathRecorder{}
	caller := writeCaller()
	caller.Project = boundProject
	cs := session(t, routes, &recordingAudit{}, caller)

	callEveryProjectTool(t, cs, boundProject)

	if routes.reaching(boundProject) < 10 {
		t.Errorf("the bound connection reached its own project only %d times: the control is vacuous", routes.reaching(boundProject))
	}
}
