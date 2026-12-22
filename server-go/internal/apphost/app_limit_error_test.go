package apphost

import (
	"strings"
	"testing"
)

// EXC-1063: the refusal says what counts against the plan's app limit.
func TestAppLimitErrorSaysWhatCounts(t *testing.T) {
	err := AppLimitError{Limit: 2, Holders: []SlotHolder{{Name: "web", Deployed: true}, {Name: "redis"}}}
	for _, want := range []string{"web", "redis (never deployed)", AppsCountedNote} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q does not say %q", err.Error(), want)
		}
	}
	for _, want := range []string{"database", "function", "preview"} {
		if !strings.Contains(AppsCountedNote, want) {
			t.Errorf("the note %q does not speak of a %s", AppsCountedNote, want)
		}
	}
}
