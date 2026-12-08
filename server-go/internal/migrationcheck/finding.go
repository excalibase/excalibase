// Package migrationcheck reads SQL before it runs and flags the statements
// that lock a table or break the application, with a safer version when one
// exists. It only advises: the caller may run the original.
package migrationcheck

import "strings"

// Engine says which dialect a script is read as.
type Engine string

const (
	Postgres Engine = "postgres"
	MySQL    Engine = "mysql"
)

const (
	CodeIndexLocksWrites     = "index_locks_writes"
	CodeConstraintScansTable = "constraint_scans_table"
	CodeColumnRewritesTable  = "column_rewrites_table"
	CodeTypeChangeRewrites   = "type_change_rewrites_table"
	CodeNotNullScansTable    = "not_null_scans_table"
	CodeBreaking             = "breaks_the_application"
	CodeMySQLNoAlgorithm     = "mysql_algorithm_unnamed"
	CodeMySQLBlocksWrites    = "mysql_blocks_writes"
	CodeScriptTooLarge       = "script_too_large"
)

// MaxScriptBytes is the longest script that is read. Each rule scans a statement end to end, so the cost
// grows with the script and anyone who can send SQL could make it large; past this the script is not read.
const MaxScriptBytes = 64 << 10

const (
	SeverityLock     = "lock"
	SeverityBreaking = "breaking"
)

// Finding is one statement the checker flags.
type Finding struct {
	Code     string `json:"code"`
	Severity string `json:"severity"`
	Message  string `json:"message"`
	// Statement is the statement's place in the script, from 1.
	Statement int `json:"statement"`
	// SafeSQL is the statement rewritten to avoid the problem, when it can be.
	SafeSQL string `json:"safeSql,omitempty"`
	// FollowUp is the statement to run afterwards to finish the change.
	FollowUp string `json:"followUp,omitempty"`
	// GraphQL and REST list the fields and endpoints an API-breaking change touches.
	GraphQL []string `json:"graphql,omitempty"`
	REST    []string `json:"rest,omitempty"`
	// Backfill is the batched backfill's request for this statement, prefilled; it is offered only while
	// that helper is on, and nothing runs it until the caller confirms.
	Backfill *BackfillOffer `json:"backfill,omitempty"`
	// RunOutsideTransaction says SafeSQL cannot run inside a transaction block.
	RunOutsideTransaction bool `json:"runOutsideTransaction,omitempty"`

	// plainMessage is Message as it reads without a backfill offer, kept for ForOutcome.
	plainMessage string

	start, end int
	// statements is how many statements the script holds.
	statements int
}

// Analyze flags what each statement of script would lock or break.
func Analyze(engine Engine, script string) []Finding {
	return AnalyzeWith(engine, script, Options{})
}

// AnalyzeWith is Analyze for a caller that can act on more than the plain advice.
func AnalyzeWith(engine Engine, script string, opts Options) []Finding {
	if len(script) > MaxScriptBytes {
		return []Finding{{
			Code: CodeScriptTooLarge, Severity: SeverityLock, Statement: 1,
			Message: "This script is larger than 64 KiB, so it was not checked. Run it in smaller parts to see what each locks or breaks.",
		}}
	}
	return analyzeWith(engine, script, opts)
}

// analyze is the pass itself, without the size cap, so a test can measure how it scales.
func analyze(engine Engine, script string) []Finding { return analyzeWith(engine, script, Options{}) }

func analyzeWith(engine Engine, script string, opts Options) []Finding {
	masked := mask(engine, script)
	code := maskComments(engine, script)
	spans := splitStatements(masked)
	var findings []Finding
	fkChecksOff := false
	created := map[string]bool{}
	for index, span := range spans {
		statement := statement{
			original: script[span.start:span.end],
			masked:   masked[span.start:span.end],
			code:     code[span.start:span.end],
			index:    index,
			count:    len(spans),
			// fkChecksOff is whether an earlier statement turned foreign_key_checks off.
			fkChecksOff: fkChecksOff,
		}
		if off, isSet := checksTurnedOff(statement.masked); isSet {
			fkChecksOff = off
		}
		var found []Finding
		if engine == MySQL {
			found = checkMySQL(statement)
		} else {
			found = checkPostgres(statement)
		}
		if bulk := bulkWriteRule(statement, engine, opts); bulk != nil {
			found = append(found, *bulk)
		}
		found = withoutNewTableLocks(found, statement.masked, created)
		noteCreatedTable(statement.masked, created)
		for _, finding := range found {
			finding.Statement = index + 1
			finding.start, finding.end = span.start, span.end
			finding.statements = len(spans)
			findings = append(findings, finding)
		}
	}
	return findings
}

// SafeScript is script with each flagged statement swapped for its safe
// version, or "" when no finding has one. A script whose safe version must
// run outside a transaction gets none when it holds other statements: they
// would run together in one implicit transaction, which Postgres refuses.
func SafeScript(script string, findings []Finding) string {
	if needsItsOwnRun(findings) {
		return ""
	}
	var out strings.Builder
	last, changed := 0, false
	for _, finding := range findings {
		if finding.SafeSQL == "" || finding.start < last {
			continue
		}
		original := script[finding.start:finding.end]
		leading := len(original) - len(strings.TrimLeft(original, " \t\r\n"))
		out.WriteString(script[last : finding.start+leading])
		out.WriteString(finding.SafeSQL)
		last = finding.start + leading + len(strings.TrimSpace(original))
		changed = true
	}
	if !changed {
		return ""
	}
	out.WriteString(script[last:])
	return out.String()
}

func needsItsOwnRun(findings []Finding) bool {
	for _, finding := range findings {
		if finding.RunOutsideTransaction && finding.SafeSQL != "" && finding.statements > 1 {
			return true
		}
	}
	return false
}

// statement is one statement twice: as written, and with strings and
// comments blanked so a keyword inside them never matches.
type statement struct {
	original, masked string
	// code is the statement with only its comments blanked.
	code string
	// index is the statement's place in the script, from 0, and count how many the script holds.
	index, count int
	// fkChecksOff is whether an earlier statement turned foreign_key_checks off.
	fkChecksOff bool
}

// with is the statement with insert placed at offset, without the space around it.
func (s statement) with(offset int, insert string) string {
	return strings.TrimSpace(s.original[:offset] + insert + s.original[offset:])
}

// withSuffix places suffix after the statement's last character of code, so
// a trailing comment keeps its place after it instead of swallowing it.
func (s statement) withSuffix(suffix string) string {
	return s.with(len(strings.TrimRight(s.code, " \t\r\n")), suffix)
}
