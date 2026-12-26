package domain

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/dbconn"
)

// Rows stored before the fix hold the driver's text, and are reworded when read (EXC-1070).
func TestAStoredMigrationFailureIsReadWithoutTheInside(t *testing.T) {
	for stored, want := range map[string]string{
		"open migration lock connection: dial tcp 10.0.0.9:5432: connect: connection refused":     dbconn.NotRun,
		"set migration lock wait: read tcp 10.0.0.2:4000->10.0.0.9:5432: i/o timeout":             dbconn.NotRun,
		"take migration lock: driver: bad connection":                                             dbconn.NotRun,
		"open connection: dial tcp: lookup db-rw.ns.svc on 10.0.0.10:53: no such host":            dbconn.Lost,
		"write tcp 10.0.0.2:4000->10.0.0.9:5432: write: broken pipe":                              dbconn.Lost,
		"open connection: x509: certificate is valid for db.internal, not other":                  dbconn.Lost,
		`pq: no pg_hba.conf entry for host "10.0.0.2", user "app", database "app", no encryption`: dbconn.Reported,
		// The database's sentence and our own stay, without the driver's name in front (EXC-1070).
		`pq: syntax error at or near "dial tcp "`:      `syntax error at or near "dial tcp "`,
		`pq: relation "nope" does not exist`:           `relation "nope" does not exist`,
		`statement 2: pq: duplicate key value "pq: x"`: `statement 2: duplicate key value "pq: x"`,
		"Nothing was applied. Run it again.":           "Nothing was applied. Run it again.",
		"create the lookup table first: no columns.":   "create the lookup table first: no columns.",
		"": "",
	} {
		record := MigrationRecord{ErrorMessage: stored, Output: stored}
		got := record.Public()
		if got.ErrorMessage != want || got.Output != want {
			t.Errorf("%q reads %q / %q, want %q", stored, got.ErrorMessage, got.Output, want)
		}
		if record.ErrorMessage != stored {
			t.Errorf("the stored record was changed: %q", record.ErrorMessage)
		}
	}
}
