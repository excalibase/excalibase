package iam

import "testing"

// EXC-1556: functions apply no schema any more, but a saved policy may name the action, and one that names an action
// which is not in the catalogue is not valid as a whole.
func TestCompileActions_APolicyThatNamesApplySchemaStaysValid(t *testing.T) {
	matcher, err := compileActions([]string{"function:Deploy", "function:ApplySchema"})
	if err != nil {
		t.Fatal(err)
	}
	if !matcher.matches("function:Deploy") {
		t.Fatal("the policy no longer allows its other action")
	}
}
