package tableimport

import (
	"errors"
	"regexp"
	"strings"

	"github.com/lib/pq"
)

// A database's message can quote a cell, and a customer's trigger writes what it likes into it. So an error of a load
// prints our sentence for the kind of fault, which names a column or a rule of the table and never a value: that is
// what reaches the log, the run's record and the audit entry (EXC-1179). The database's own words are read only
// through DatabaseWords, for the answer to the caller, whose rows they are.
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
	refused    = "the database refused the import"
)

// triggerContext marks an error raised by a customer's own function, which writes the rule and column names too.
const triggerContext = "PL/pgSQL function"

// DatabaseError is a refusal of the database that the import has no sentence for. It keeps the SQLSTATE alone.
type DatabaseError struct{ State string }

func (e *DatabaseError) Error() string { return refused + " (SQLSTATE " + e.State + ")" }

// FromDatabase is a database's error as a load returns it. chunkLines maps a COPY error's line to the file's.
func FromDatabase(err error, chunkLines []int) error { return classify(err, chunkLines) }

// DatabaseWords is err as the database said it, for the caller's answer and nothing else: never log or keep it.
// It is false for an error that holds none of the database's words.
func DatabaseWords(err error) (message string, rows []RowError, ok bool) {
	var fileErr *FileError
	if errors.As(err, &fileErr) && fileErr.told != "" {
		return fileErr.told, nil, true
	}
	var rowErrs *RowErrors
	if !errors.As(err, &rowErrs) {
		return "", nil, false
	}
	said := make([]RowError, len(rowErrs.Errors))
	for i, row := range rowErrs.Errors {
		if row.told != nil {
			row, ok = *row.told, true
		}
		said[i] = row
	}
	if !ok {
		return "", nil, false
	}
	return (&RowErrors{Errors: said}).Error(), said, true
}

var copyColumnPattern = regexp.MustCompile(`COPY [^,]+, line \d+, column ([^:\n]+)`)

func rowError(pqErr *pq.Error, line int) RowError {
	message, known := rowFaults[pqErr.Code]
	if !known {
		message = badValue
		if strings.HasPrefix(string(pqErr.Code), "23") {
			message = brokenRule
		}
	}
	column := pqErr.Column
	if match := copyColumnPattern.FindStringSubmatch(pqErr.Where); column == "" && match != nil {
		column = match[1]
	}
	kept := RowError{Line: line, Message: message}
	if !strings.Contains(pqErr.Where, triggerContext) {
		kept.Column = column
		if pqErr.Constraint != "" {
			kept.Message += " (" + pqErr.Constraint + ")"
		}
	}
	kept.told = &RowError{Line: line, Column: column, Message: pqErr.Message}
	return kept
}
