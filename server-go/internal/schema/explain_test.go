package schema

import (
	"strings"
	"testing"
)

func TestExplainPrefix(t *testing.T) {
	cases := []struct {
		name, sql, prefix, refusal string
	}{
		{"plain select", "SELECT * FROM orders", "EXPLAIN (FORMAT TEXT) ", ""},
		{"a parameter", "SELECT * FROM orders WHERE id = $1", "EXPLAIN (GENERIC_PLAN, FORMAT TEXT) ", ""},
		{"a dollar sign in a string is no parameter", "SELECT '$1'", "EXPLAIN (FORMAT TEXT) ", ""},
		{"a dollar sign in a dollar quote is no parameter", "SELECT $q$ $1 $q$", "EXPLAIN (FORMAT TEXT) ", ""},
		{"a dollar sign in a comment is no parameter", "SELECT 1 -- $1", "EXPLAIN (FORMAT TEXT) ", ""},
		{"empty", "  ", "", "give the statement to plan"},
		{"explain itself", "EXPLAIN SELECT 1", "", "not EXPLAIN"},
		{"explain analyze", "explain (analyze) delete from t", "", "not EXPLAIN"},
		{"explain behind a comment", "/* x */ -- y\n EXPLAIN ANALYZE SELECT 1", "", "not EXPLAIN"},
		{"explain behind a parenthesis", "( explain select 1)", "", "not EXPLAIN"},
		{"too long", "SELECT '" + strings.Repeat("a", MaxReadOnlySQL) + "'", "", "too long"},
		{"a function that acts outside the transaction", "SELECT pg_cancel_backend(1)", "", "pg_cancel_backend"},
	}
	for _, tc := range cases {
		prefix, refusal := explainPrefix(tc.sql)
		if tc.refusal == "" && (refusal != "" || prefix != tc.prefix) {
			t.Errorf("%s: prefix %q refusal %q, want prefix %q", tc.name, prefix, refusal, tc.prefix)
		}
		if tc.refusal != "" && !strings.Contains(refusal, tc.refusal) {
			t.Errorf("%s: refusal %q, want it to contain %q", tc.name, refusal, tc.refusal)
		}
	}
}

func TestGenericArguments_OneNullPerParameter(t *testing.T) {
	if got := genericArguments(explainPlain, "SELECT $1"); got != nil {
		t.Errorf("plain plan takes none: %v", got)
	}
	if got := genericArguments(explainGeneric, "SELECT $1, $3 /* $9 */ , '$7'"); len(got) != 3 {
		t.Errorf("want 3, got %d", len(got))
	}
	if got := genericArguments(explainGeneric, "SELECT $99999999"); len(got) != 0 {
		t.Errorf("an absurd parameter number is not prepared for: %d", len(got))
	}
}
