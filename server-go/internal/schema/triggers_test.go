package schema

import (
	"errors"
	"testing"
)

// A trigger timing or event the caller got wrong is the caller's input error (a 400), not a server failure (EXC-1069, B52).
func TestAnInvalidTriggerTimingOrEventIsAnInputError(t *testing.T) {
	for name, err := range map[string]error{
		"timing":       ValidateTriggerTiming("DURING"),
		"event":        ValidateTriggerEvent("SELECT"),
		"built timing": buildErr(CreateTriggerRequest{Name: "t", Table: "x", Timing: "DURING", Event: "INSERT", Function: "f"}),
		"built event":  buildErr(CreateTriggerRequest{Name: "t", Table: "x", Timing: "BEFORE", Event: "SELECT", Function: "f"}),
	} {
		var input *InputError
		if !errors.As(err, &input) {
			t.Errorf("%s: %v is not an *InputError", name, err)
		}
	}
	if err := ValidateTriggerTiming("instead of"); err != nil {
		t.Errorf("a valid timing was refused: %v", err)
	}
}

func buildErr(req CreateTriggerRequest) error {
	_, err := buildCreateTriggerSQL(req)
	return err
}
