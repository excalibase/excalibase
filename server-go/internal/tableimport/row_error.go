package tableimport

import (
	"regexp"
	"strings"

	"github.com/lib/pq"
)

// A refused row's message is kept with the import's record (EXC-1179), and Postgres quotes the cell in its own, so
// the message here is our sentence for the kind of fault. It names a column or a rule of the table, never a value.
var rowFaults = map[pq.ErrorCode]string{
	"22001": "the text is longer than the column allows",
	"22003": "the number is out of range for the column",
	"22007": "not a valid date or time",
	"22008": "not a valid date or time",
	"22021": "the text has a character the database cannot store",
	"22P02": "not a valid value for the column",
	"23502": "the column needs a value",
	"23503": "the row points at a row that does not exist",
	"23505": "a row with the same unique value already exists",
	"23514": "the row breaks a check rule",
}

const (
	badValue   = "the value does not fit the column"
	brokenRule = "the row breaks a rule of the table"
)

var copyColumnPattern = regexp.MustCompile(`COPY [^,]+, line \d+, column ([^:\n]+)`)

func rowError(pqErr *pq.Error, line int) RowError {
	message, known := rowFaults[pqErr.Code]
	if !known {
		message = badValue
		if strings.HasPrefix(string(pqErr.Code), "23") {
			message = brokenRule
		}
	}
	if pqErr.Constraint != "" {
		message += " (" + pqErr.Constraint + ")"
	}
	column := pqErr.Column
	if match := copyColumnPattern.FindStringSubmatch(pqErr.Where); column == "" && match != nil {
		column = match[1]
	}
	return RowError{Line: line, Column: column, Message: message}
}
