package pgonce

import "testing"

func TestOnlyAStatementThatReadsIsARead(t *testing.T) {
	for query, want := range map[string]bool{
		"SELECT 1": true, "\n\t select id FROM x WHERE updated_at > now()": true,
		"WITH a AS (SELECT 1) SELECT * FROM a": true, "with d AS (DELETE FROM x RETURNING id) SELECT * FROM d": false,
		"INSERT INTO x VALUES (1) RETURNING id": false, "UPDATE x SET a = 1 RETURNING a": false,
		"CREATE TABLE x (a int)": false, "": false,
		"SELECT 1; DELETE FROM x": false, "SELECT a\n\t-- one; two\n FROM x": true, "SELECT 1\n-- a\n; DELETE FROM x": false, "SELECT 1;\n": true, "SELECT(1)": true,
		"WITH d AS(INSERT INTO x VALUES (1) RETURNING id) SELECT * FROM d":                              false,
		"WITH d AS (MERGE INTO x USING y ON true WHEN MATCHED THEN DELETE RETURNING 1) SELECT * FROM d": false,
		"WITH a AS (SELECT deleted_at FROM x WHERE what = 'DELETE') SELECT * FROM a":                    true,
	} {
		if got := IsRead(query); got != want {
			t.Errorf("IsRead(%q) = %v", query, got)
		}
	}
}
