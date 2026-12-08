package migrationcheck

// ForOutcome is the advice for a script after it ran. The batched backfill is offered for a statement that has not been
// applied, so it stays only when the script failed and was rolled back; after a success the finding is the plain warning,
// because running the same UPDATE again would apply it twice. A MySQL script of several statements that failed may be
// partly applied (DDL commits by itself), so it gets no offer either. The findings given are not changed.
func ForOutcome(engine Engine, findings []Finding, applied bool) []Finding {
	out := make([]Finding, len(findings))
	copy(out, findings)
	for i := range out {
		if out[i].Backfill == nil {
			continue
		}
		if applied || (engine == MySQL && out[i].statements > 1) {
			out[i].Backfill = nil
			if out[i].plainMessage != "" {
				out[i].Message = out[i].plainMessage
			}
		}
	}
	return out
}

// SafeScriptAfter is the rewritten script to hand back once script has run, or "". The rewrite keeps every statement
// of the script, so after a success one that holds a bulk UPDATE or DELETE would apply that data change a second time
// if run: it is dropped there. Other rewrites (an index built CONCURRENTLY, say) stay, as a version for the next run.
func SafeScriptAfter(script string, findings []Finding, applied bool) string {
	if applied {
		for _, finding := range findings {
			if finding.Code == CodeBulkWriteLocksRows {
				return ""
			}
		}
	}
	return SafeScript(script, findings)
}
