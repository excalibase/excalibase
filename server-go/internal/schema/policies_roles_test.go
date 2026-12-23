package schema

import (
	"errors"
	"strings"
	"testing"
)

// With no role the statement was "TO  USING", and the customer read Postgres's syntax error (EXC-1069).
func TestAPolicyWithoutARoleIsRefusedInPlainWords(t *testing.T) {
	using := "true"
	_, err := buildCreatePolicySQL(CreatePolicyRequest{Name: "p", Table: "notes", Command: "SELECT", Using: &using})
	var input *InputError
	if !errors.As(err, &input) || !strings.Contains(err.Error(), "at least one role") {
		t.Fatalf("err = %v", err)
	}
}
