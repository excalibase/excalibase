package tableimport

import (
	"errors"
	"regexp"
	"strings"

	"github.com/lib/pq"
)

// The caller reads the database's own message about their own row. An import's record and its audit entry are kept
// (EXC-1179), and that message can quote the cell, so they keep our sentence for the kind of fault instead. It names
// a column or a rule of the table, never a value.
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

// Storable is err as it may be kept: the database's own words replaced by ours.
func Storable(err error) error {
	var rowErrs *RowErrors
	if errors.As(err, &rowErrs) {
		kept := make([]RowError, len(rowErrs.Errors))
		for i, row := range rowErrs.Errors {
			if row.Stored != nil {
				row = *row.Stored
			}
			kept[i] = row
		}
		return &RowErrors{Errors: kept}
	}
	var fileErr *FileError
	if errors.As(err, &fileErr) && fileErr.Stored != "" {
		return &FileError{Line: fileErr.Line, Msg: fileErr.Stored}
	}
	return err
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
	return RowError{Line: line, Column: column, Message: pqErr.Message, Stored: &kept}
}
