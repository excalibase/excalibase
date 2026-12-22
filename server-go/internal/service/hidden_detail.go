package service

import (
	"fmt"
	"log"
)

// detailedError is a refusal whose own words are safe for a customer and whose
// cause is not: a store error, a node list, a figure of the platform's room.
// Error() is the sentinel's sentence only; Detail() is the full text and goes to
// the log, where the staff read it (EXC-1066, EXC-1070).
type detailedError struct {
	kind   error
	detail string
}

func (e *detailedError) Error() string { return e.kind.Error() }

func (e *detailedError) Unwrap() error { return e.kind }

// Detail is the sentinel with its cause, for the log and the staff.
func (e *detailedError) Detail() string { return e.kind.Error() + ": " + e.detail }

// withDetail is the sentinel carrying a cause a customer must not read; the cause is logged here, once.
func withDetail(kind error, format string, args ...any) error {
	refused := detailed(kind, fmt.Sprintf(format, args...))
	log.Printf("INFO: %s", refused.(*detailedError).Detail())
	return refused
}

// detailed is withDetail without the log line, for a package-level value built once at start.
func detailed(kind error, detail string) error { return &detailedError{kind: kind, detail: detail} }
