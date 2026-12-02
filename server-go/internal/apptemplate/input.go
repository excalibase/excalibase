package apptemplate

import (
	"errors"
	"fmt"
	"regexp"
)

const (
	// MaxInputs bounds what one template asks the deployer for.
	MaxInputs = 5
	// MaxInputLength bounds one typed-in value; a Cloudflare tunnel token is a few hundred characters.
	MaxInputLength   = 4096
	maxInputLabel    = 80
	maxInputDescribe = 400
)

// ErrBadInput refuses a deploy whose typed-in values do not match the template's inputs.
// Its messages name the input, never the value.
var ErrBadInput = errors.New("invalid template input")

var validInputName = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)

// InputSpec is one value the deployer types in on deploy. It is always a
// secret: stored in the app's own vault entry and never shown again.
type InputSpec struct {
	Name        string `json:"name"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// InputValues are the values a deployer typed in, by input name. They never print.
type InputValues map[string]string

func (InputValues) String() string   { return "[input values]" }
func (InputValues) GoString() string { return "[input values]" }

// inputUse tracks which declared inputs a template's variables read.
type inputUse map[string]bool

func (t *Template) validateInputs() (inputUse, error) {
	if len(t.Inputs) > MaxInputs {
		return nil, invalid("a template declares at most %d inputs", MaxInputs)
	}
	declared := make(inputUse, len(t.Inputs))
	for _, input := range t.Inputs {
		switch {
		case !validInputName.MatchString(input.Name):
			return nil, invalid("input name %q must be upper-case letters, digits or underscores, starting with a letter", input.Name)
		case hasKey(declared, input.Name):
			return nil, invalid("input %s is declared twice", input.Name)
		case input.Label == "" || len(input.Label) > maxInputLabel:
			return nil, invalid("input %s: label must be 1-%d characters", input.Name, maxInputLabel)
		case len(input.Description) > maxInputDescribe:
			return nil, invalid("input %s: description exceeds %d characters", input.Name, maxInputDescribe)
		}
		declared[input.Name] = false
	}
	return declared, nil
}

func hasKey(use inputUse, name string) bool {
	_, ok := use[name]
	return ok
}

func (use inputUse) use(e *expr) error {
	if e == nil || e.kind != exprInput {
		return nil
	}
	if !hasKey(use, e.variable) {
		return fmt.Errorf("no input %s is declared", e.variable)
	}
	use[e.variable] = true
	return nil
}

func (use inputUse) unused() error {
	for name, used := range use {
		if !used {
			return invalid("input %s is declared and not used", name)
		}
	}
	return nil
}

// CheckInputs holds the typed-in values to the template's inputs: each one
// given, none other, each 1-MaxInputLength printable characters with no space.
func (t *Template) CheckInputs(given InputValues) error {
	declared := make(map[string]bool, len(t.Inputs))
	for _, input := range t.Inputs {
		declared[input.Name] = true
		value, ok := given[input.Name]
		if !ok || value == "" {
			return fmt.Errorf("%w: %s is required", ErrBadInput, input.Name)
		}
		if len(value) > MaxInputLength || !printableWord(value) {
			return fmt.Errorf("%w: %s must be 1-%d printable characters with no spaces", ErrBadInput, input.Name, MaxInputLength)
		}
	}
	for name := range given {
		if !declared[name] {
			return fmt.Errorf("%w: the template takes no input named %q", ErrBadInput, inputNameForError(name))
		}
	}
	return nil
}

// inputNameForError keeps a caller's key out of an error unless it is shaped like a name.
func inputNameForError(name string) string {
	if validInputName.MatchString(name) {
		return name
	}
	return "(invalid name)"
}

func printableWord(value string) bool {
	for i := 0; i < len(value); i++ {
		if value[i] < '!' || value[i] > '~' {
			return false
		}
	}
	return true
}
