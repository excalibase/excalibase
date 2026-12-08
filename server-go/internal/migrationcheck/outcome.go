package migrationcheck

// Outcome is what is known of a script after it ran.
type Outcome int

const (
	// OutcomeRan: the script applied.
	OutcomeRan Outcome = iota
	// OutcomeRefused: the database server answered with an error, so a single statement did not apply.
	OutcomeRefused
	// OutcomeUnknown: the run ended some other way (a lost connection, a cancelled or timed-out request), so a statement
	// may have landed.
	OutcomeUnknown
)

// ForOutcome is the advice for a script after it ran. The batched backfill is offered for a statement that has not
// been applied, so it stays only when the server refused a script of one statement: after a success, and after a run
// that may have landed (a lost connection) or a script that may be partly applied (several statements: MySQL commits DDL
// by itself, a Postgres script can hold its own COMMIT), the finding is the plain warning, because running the same
// UPDATE again could apply it twice. The findings given are not changed.
func ForOutcome(findings []Finding, outcome Outcome) []Finding {
	out := make([]Finding, len(findings))
	copy(out, findings)
	for i := range out {
		if out[i].Backfill == nil || offerStands(out[i], outcome) {
			continue
		}
		out[i].Backfill = nil
		if out[i].plainMessage != "" {
			out[i].Message = out[i].plainMessage
		}
	}
	return out
}

func offerStands(finding Finding, outcome Outcome) bool {
	return outcome == OutcomeRefused && finding.statements == 1
}

// SafeScriptAfter is the rewritten script to hand back once script has run, or "". The rewrite keeps every statement
// of the script, so one that holds a bulk UPDATE or DELETE would apply that data change a second time if run: it is
// dropped unless the server refused a script of one statement. Other rewrites (an index built CONCURRENTLY, say) stay,
// as a version for the next run.
func SafeScriptAfter(script string, findings []Finding, outcome Outcome) string {
	for _, finding := range findings {
		if finding.Code == CodeBulkWriteLocksRows && !offerStands(finding, outcome) {
			return ""
		}
	}
	return SafeScript(script, findings)
}
