package warmpool

import (
	"strings"
	"testing"
)

func TestParseClientWork(t *testing.T) {
	work, err := ParseClientWork("12|1700000000000000|1\n")
	if err != nil || work != (ClientWork{Calls: 12, StatsReset: 1700000000000000, Running: 1}) {
		t.Fatalf("%+v %v", work, err)
	}
	for _, out := range []string{"", "12|3", "a|b|c", "1|2|3\n4|5|6", "ERROR:  syntax error"} {
		if _, err := ParseClientWork(out); err == nil {
			t.Errorf("%q read as a reading", out)
		}
	}
}

// The idle pause counts by the serverless sleep's rules: its role list and its
// idea of a ping, not a second copy of them.
func TestClientWorkScriptSharesTheSleepRules(t *testing.T) {
	for _, documentDB := range []bool{false, true} {
		script := ClientWorkScript(documentDB)
		for _, shared := range []string{platformRoles, pingStatement, pingSession} {
			if !strings.Contains(script, shared) || !strings.Contains(activitySQL, shared) {
				t.Errorf("documentDB %v: %s is not shared", documentDB, shared)
			}
		}
	}
}
