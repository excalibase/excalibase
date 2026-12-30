package pgkeepalive

import "testing"

func TestOnlyAStatementThatReadsIsARead(t *testing.T) {
	for query, want := range map[string]bool{
		"SELECT 1": true, "\n\t select id FROM x WHERE updated_at > now()": true,
		"WITH a AS (SELECT 1) SELECT * FROM a": true, "with d AS (DELETE FROM x RETURNING id) SELECT * FROM d": false,
		"INSERT INTO x VALUES (1) RETURNING id": false, "UPDATE x SET a = 1 RETURNING a": false,
		"CREATE TABLE x (a int)": false, "": false,
	} {
		if got := isRead(query); got != want {
			t.Errorf("isRead(%q) = %v", query, got)
		}
	}
}
