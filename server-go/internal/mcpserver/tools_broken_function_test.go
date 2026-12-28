package mcpserver

import (
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

// EXC-1385: a function whose record cannot be read is listed marked.
func TestFunctionTools_AnUnreadableFunctionIsListedMarked(t *testing.T) {
	router := chi.NewRouter()
	router.Get("/api/projects/{projectId}/functions/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"id":"good","name":"good","version":1,"active":true},{"id":"bad","name":"bad","version":3,"broken":true}]`))
	})
	cs := invokeSession(t, router)
	list := callTool(t, cs, "list_functions", map[string]any{"project_id": testProjectA})
	if text := resultText(list); strings.Count(text, `"broken":true`) != 1 {
		t.Errorf("list_functions: %s", text)
	}
}
