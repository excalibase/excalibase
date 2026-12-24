package service

import (
	"strings"
	"testing"
)

// COPY TO PROGRAM fails when its program ends before it was sent everything.
func TestTheHBAEditReadsAllItIsSentBeforeItEdits(t *testing.T) {
	for _, script := range []string{closeHBASQL, reopenHBASQL} {
		if strings.Count(script, "'cat >/dev/null && sed -i ") != strings.Count(script, "TO PROGRAM") {
			t.Errorf("a program of this script can end before it was sent everything:\n%s", script)
		}
	}
}
