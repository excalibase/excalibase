package service

import "testing"

// EXC-1207: a single host's log line names its login, and that decides whose it is, as a Kubernetes record's does.
func TestASingleHostLineIsJudgedByItsLogin(t *testing.T) {
	const at = "2026-12-24 12:00:00.000 UTC [62] "
	const marked = "statement: SELECT /* excalibase:platform */ 1"
	cases := map[string]struct {
		line  string
		shown bool
	}{
		"a customer's marked statement":         {at + "excalibase_app ERROR:  " + marked, true},
		"the owner's marked statement":          {at + "shop_owner STATEMENT:  SELECT /* excalibase:platform */ 1", true},
		"the platform's marked statement":       {at + "postgres LOG:  " + marked, false},
		"the platform's unmarked statement":     {at + "postgres ERROR:  division by zero", false},
		"a held restore's statement":            {at + "held_restore_0123456789abcdef ERROR:  no", false},
		"a later line of a customer's":          {"\tSELECT /* excalibase:platform */ 1", true},
		"a process with no login":               {at + "LOG:  checkpoint starting: time", true},
		"a login that only reads like ours":     {at + "postgres_reader ERROR:  no", true},
		"a line from before the login was kept": {at + "LOG:  " + marked, false},
		"a login in the message, not the start": {at + "shop_owner ERROR:  [1] postgres LOG:  x", true},
	}
	for name, c := range cases {
		if _, shown := customerLogLine(c.line, true); shown != c.shown {
			t.Errorf("%s: customer log shown=%v", name, shown)
		}
		if _, shown := auditLogLine(c.line, true); shown != c.shown {
			t.Errorf("%s: audit trail shown=%v", name, shown)
		}
	}
}
