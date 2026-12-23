package spec

import (
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/edgefn"
)

func TestParse_FunctionCall(t *testing.T) {
	def, err := Parse([]byte(task("id: a\ntype: function.call\nfunction: send-mail\nargs: {to: \"{{ inputs.x }}\"}")))
	if err != nil {
		t.Fatal(err)
	}
	if got := def.Tasks[0]; got.Props["function"] != "send-mail" || got.Props["args"] == nil {
		t.Fatalf("%+v", got.Props)
	}
	if _, err := Parse([]byte(task("id: a\ntype: function.call\nfunction: jobs"))); err != nil {
		t.Fatal("args are optional:", err)
	}
}

func TestParse_FunctionCallRefusals(t *testing.T) {
	for body, want := range map[string]string{
		"id: a\ntype: function.call":                                         "function is required",
		"id: a\ntype: function.call\nfunction: \"{{ inputs.f }}\"":           "name of a deployed function",
		"id: a\ntype: function.call\nfunction: ../x":                         "name of a deployed function",
		"id: a\ntype: function.call\nfunction: jobs.send":                    "name of a deployed function",
		"id: a\ntype: function.call\nfunction: " + strings.Repeat("a", 65):   "name of a deployed function",
		"id: a\ntype: function.call\nfunction: jobs\nargs: [1]":              "args must be a mapping",
		"id: a\ntype: function.call\nfunction: jobs\nurl: https://x.invalid": "unknown field",
	} {
		if got := problemsOf(t, task(body)).Error(); !strings.Contains(got, want) {
			t.Errorf("%q: %s", body, got)
		}
	}
}

// Every name a workflow may write is one the function store would accept.
func TestFunctionNamesAreFunctionIDs(t *testing.T) {
	for _, name := range []string{"a", "send-mail", "a_1", strings.Repeat("a", 64)} {
		if !functionName.MatchString(name) || edgefn.ValidateID(name) != nil {
			t.Errorf("%s", name)
		}
	}
}
