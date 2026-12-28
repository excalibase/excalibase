package apphost

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// A variable's value opts in to a project's shared variable with ${{ shared.NAME }}, the same
// ${{ ... }} form app templates use. Nothing is injected without it, and an app's own variable of
// the same name is untouched: the reference decides where the shared value goes.
const (
	sharedOpen   = "${{"
	sharedClose  = "}}"
	sharedPrefix = "shared."
)

var (
	// ErrSharedVariableUnknown is a reference to a name the project has no shared variable for.
	ErrSharedVariableUnknown = errors.New("the project has no shared variable of that name")
	// ErrSharedReferenceInvalid is a ${{ shared.* }} written in a way that names nothing.
	ErrSharedReferenceInvalid = errors.New("invalid shared variable reference")

	sharedRefStart = regexp.MustCompile(`\$\{\{\s*shared\.`)
)

// HasSharedRef reports whether the value uses ${{ shared.* }} at all, well formed or not.
func HasSharedRef(value string) bool {
	return sharedRefStart.MatchString(value)
}

// ExpandShared replaces every ${{ shared.NAME }} with what resolve gives for NAME. Anything else,
// including other ${{ ... }} text, is kept as written, and a resolved value is not scanned again.
// An unknown or malformed reference is an error: a deploy must never run with an empty value.
func ExpandShared(value string, resolve func(name string) (string, error)) (string, error) {
	var out strings.Builder
	rest := value
	for {
		open := strings.Index(rest, sharedOpen)
		if open < 0 {
			break
		}
		closing := strings.Index(rest[open:], sharedClose)
		if closing < 0 {
			if HasSharedRef(rest[open:]) {
				return "", domain.Refuse(ErrSharedReferenceInvalid, "a ${{ shared. reference is not closed with }}")
			}
			break
		}
		inner := strings.TrimSpace(rest[open+len(sharedOpen) : open+closing])
		end := open + closing + len(sharedClose)
		if !strings.HasPrefix(inner, sharedPrefix) {
			// Not ours, but a reference may sit inside it: scan on from just past its opening.
			out.WriteString(rest[:open+len(sharedOpen)])
			rest = rest[open+len(sharedOpen):]
			continue
		}
		name := strings.TrimPrefix(inner, sharedPrefix)
		if err := ValidateEnvName(name); err != nil {
			return "", domain.Refuse(ErrSharedReferenceInvalid, "%q is not a variable name", name)
		}
		resolved, err := resolve(name)
		if err != nil {
			if errors.Is(err, ErrSharedVariableUnknown) {
				err = fmt.Errorf("%w: %w", domain.Say(fmt.Sprintf("shared variable %q: %s", name, ErrSharedVariableUnknown)), err)
			}
			return "", fmt.Errorf("shared variable %q: %w", name, err)
		}
		out.WriteString(rest[:open])
		out.WriteString(resolved)
		rest = rest[end:]
	}
	out.WriteString(rest)
	return out.String(), nil
}
