package service

import (
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/logdrain"
)

// The collector can hold one pod line in two streams (its namespace's plan label arriving late), and a customer read
// every line twice (EXC-1070). The same line at the same nanosecond is one line.
func TestALineKeptInTwoStreamsIsReadOnce(t *testing.T) {
	got := newestFirstText([][]string{{"2", "b"}, {"1", "a"}, {"2", "b"}, {"2", "c"}, {"3", "a"}, {"1", "a"}})
	if want := "a\nb\nc\na\n"; got != want {
		t.Errorf("search = %q, want %q", got, want)
	}
	lines := shownLines([]logdrain.Line{{TS: 1, Line: "a"}, {TS: 1, Line: "a"}, {TS: 2, Line: "b"}, {TS: 2, Line: "c"}, {TS: 2, Line: "b"},
		{TS: 2}, {TS: 3, Line: "a"}})
	want := []logdrain.Line{{TS: 1, Line: "a"}, {TS: 2, Line: "b"}, {TS: 2, Line: "c"}, {TS: 3, Line: "a"}}
	if !slices.Equal(lines, want) {
		t.Errorf("drain = %v, want %v", lines, want)
	}
}
