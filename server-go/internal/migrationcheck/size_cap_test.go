package migrationcheck

import (
	"strings"
	"testing"
)

// Every rule reads a statement end to end, so the work grows with the script. A script past the cap is
// not read at all (one finding says so) and a script just under it finishes quickly, whatever its shape.
func TestAScriptPastTheCapIsNotReadAndSaysSo(t *testing.T) {
	big := "ALTER TABLE t ADD COLUMN a int;" + strings.Repeat(" ", MaxScriptBytes)
	for _, engine := range []Engine{Postgres, MySQL} {
		got := Analyze(engine, big)
		if len(got) != 1 || got[0].Code != CodeScriptTooLarge || got[0].Statement != 1 {
			t.Fatalf("%s: got %+v", engine, got)
		}
	}
}

func TestAScriptAtTheCapIsStillRead(t *testing.T) {
	sql := "CREATE INDEX i ON t (a);" + strings.Repeat(" ", MaxScriptBytes-len("CREATE INDEX i ON t (a);"))
	if got := codes(Analyze(Postgres, sql)); len(got) != 1 || got[0] != CodeIndexLocksWrites {
		t.Errorf("got %v", got)
	}
}
