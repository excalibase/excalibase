package mcpserver

import (
	"strings"
	"testing"
)

// EXC-1326: an assistant that reads or removes apps is told what an app's disk does not keep.
func TestAppToolsSayADiskHasNoBackup(t *testing.T) {
	cs := session(t, newFakeRoutes(), nil, Caller{})
	listed, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	told := map[string]bool{"list_apps": false, "create_app": false, "delete_app": false}
	for _, tool := range listed.Tools {
		if _, ok := told[tool.Name]; ok {
			told[tool.Name] = strings.Contains(tool.Description, "no backup and lives on one server") &&
				strings.Contains(tool.Description, "database or file storage")
		}
	}
	for name, says := range told {
		if !says {
			t.Errorf("%s does not say a disk has no backup", name)
		}
	}
}
