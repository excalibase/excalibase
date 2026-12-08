package migrationcheck

import (
	"regexp"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/backfill"
)

const (
	CodeBulkWriteLocksRows = "bulk_write_locks_rows"

	// defaultBackfillBatch is the rows per batch an offer starts from.
	defaultBackfillBatch = 1000

	whereKeyword = "where"
)

// Options say what the caller can act on, so advice never offers what is switched off.
type Options struct {
	// OfferBackfill adds the batched backfill's request to a bulk UPDATE: FEATURE_BACKFILL is on.
	OfferBackfill bool
}

// BackfillOffer is the request the batched backfill takes, prefilled from the statement. Nothing runs it:
// the caller confirms it.
type BackfillOffer struct {
	SQL       string `json:"sql"`
	BatchSize int    `json:"batchSize"`
	PauseMs   int    `json:"pauseMs"`
}

var (
	updateStmt = regexp.MustCompile(`(?is)^\s*update\b`)
	deleteStmt = regexp.MustCompile(`(?is)^\s*delete\s+from\b`)
	// narrowing is an equality or an IN list in the WHERE: a handful of rows, as far as text can tell.
	narrowing = regexp.MustCompile(`(?is)(?:^|[^<>!=:])=(?:[^=]|$)|\bin\s*\(`)
)

// bulkWriteRule flags an UPDATE or DELETE that nothing narrows. A narrow WHERE is an equality or an IN list;
// no WHERE, or one that only tests IS NULL, ranges or functions, can touch the whole table in one transaction.
func bulkWriteRule(s statement, engine Engine, opts Options) *Finding {
	isUpdate := updateStmt.MatchString(s.masked)
	if !isUpdate && !deleteStmt.MatchString(s.masked) {
		return nil
	}
	if narrowing.MatchString(topLevelWhere(s.masked)) {
		return nil
	}
	finding := &Finding{
		Code: CodeBulkWriteLocksRows, Severity: SeverityLock,
		Message: "This statement is not narrowed to a few rows, so it holds a lock on every row it changes, and keeps its transaction open, until it " +
			"has gone through the whole table. Change the rows in batches that each commit on their own.",
	}
	statement := strings.TrimSpace(s.original)
	if !opts.OfferBackfill || !isUpdate || !backfillAccepts(engine, statement) {
		return finding
	}
	finding.plainMessage = finding.Message
	finding.Message = "This UPDATE is not narrowed to a few rows, so it holds a lock on every row it changes, and keeps its transaction open, until it " +
		"has gone through the whole table. Run it as a batched backfill: it walks the table by primary key, commits each batch on its own and waits out a busy lock. " +
		"Write it so running it twice is harmless, such as SET col = value WHERE col IS NULL."
	finding.Backfill = &BackfillOffer{SQL: statement, BatchSize: defaultBackfillBatch}
	return finding
}

// backfillAccepts is whether the helper's own parser takes the statement.
func backfillAccepts(engine Engine, statement string) bool {
	dialect := backfill.Postgres
	if engine == MySQL {
		dialect = backfill.MySQL
	}
	_, err := backfill.ParseUpdate(statement, dialect)
	return err == nil
}

// topLevelWhere is the text after the statement's own WHERE, not one inside a subquery: "" when it has none.
func topLevelWhere(masked string) string {
	depth := 0
	for index := 0; index < len(masked); index++ {
		switch masked[index] {
		case '(':
			depth++
		case ')':
			depth--
		default:
			if depth == 0 && whereAt(masked, index) {
				return masked[index+len(whereKeyword):]
			}
		}
	}
	return ""
}

func whereAt(masked string, index int) bool {
	end := index + len(whereKeyword)
	if end > len(masked) || !strings.EqualFold(masked[index:end], whereKeyword) {
		return false
	}
	return (index == 0 || !isNameByte(masked[index-1])) && (end == len(masked) || !isNameByte(masked[end]))
}
