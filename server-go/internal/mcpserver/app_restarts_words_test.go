package mcpserver

import (
	"strings"
	"testing"
)

// An agent is told what Studio tells: no plan to choose (EXC-1640).
func TestAContainerOutOfMemoryNamesSupport(t *testing.T) {
	note := restartNote(appView{Name: "web", Restarts: &appRestarts{Count: 2, LastReason: "OOMKilled"}})
	if !strings.HasSuffix(note, "Lower its memory use, or write to support.") {
		t.Errorf("note = %q", note)
	}
}
