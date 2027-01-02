package spec

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

const inputFlow = `id: f
inputs:
  - {id: name, type: STRING, required: true}
  - {id: count, type: INT, default: 3}
  - {id: ratio, type: FLOAT}
  - {id: dry, type: BOOL, default: false}
  - {id: payload, type: JSON}
  - {id: day, type: DATE}
tasks:
  - {id: a, type: log, message: x}
`

func TestResolveInputs_CoercesAndDefaults(t *testing.T) {
	d := mustParse(t, inputFlow)
	got, err := ResolveInputs(d, map[string]any{
		"name": "n", "ratio": "1.5", "payload": `{"a":1}`, "day": "2026-12-23",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := "map[count:3 day:2026-12-23 dry:false name:n payload:map[a:1] ratio:1.5]"
	if fmt.Sprint(got) != want {
		t.Fatalf("got %v want %s", got, want)
	}
	// Values as JSON decoding hands them over.
	got, err = ResolveInputs(d, map[string]any{"name": "n", "count": float64(7), "dry": "true"})
	if err != nil || got["count"] != 7 || got["dry"] != true {
		t.Fatalf("got %v %v", got, err)
	}
}

func TestResolveInputs_Refusals(t *testing.T) {
	d := mustParse(t, inputFlow)
	cases := []struct {
		name  string
		given map[string]any
		path  string
		want  string
	}{
		{"required", map[string]any{}, "inputs.name", "required"},
		{"null is absent", map[string]any{"name": nil}, "inputs.name", "required"},
		{"undeclared", map[string]any{"name": "n", "x": 1}, "inputs.x", "not declared"},
		{"string", map[string]any{"name": 1}, "inputs.name", "STRING"},
		{"int", map[string]any{"name": "n", "count": 1.5}, "inputs.count", "INT"},
		{"float", map[string]any{"name": "n", "ratio": "abc"}, "inputs.ratio", "FLOAT"},
		{"nan", map[string]any{"name": "n", "ratio": "NaN"}, "inputs.ratio", "FLOAT"},
		{"bool", map[string]any{"name": "n", "dry": "yes please"}, "inputs.dry", "BOOL"},
		{"json", map[string]any{"name": "n", "payload": "{"}, "inputs.payload", "JSON"},
		{"date", map[string]any{"name": "n", "day": "23/12/2026"}, "inputs.day", "DATE"},
		{"long string", map[string]any{"name": strings.Repeat("x", maxInputValueBytes+1)}, "inputs.name", "larger than"},
		{"big json", map[string]any{"name": "n", "payload": []any{strings.Repeat("x", maxInputValueBytes)}}, "inputs.payload", "larger than"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := ResolveInputs(d, c.given)
			var ie *InputError
			if !errors.As(err, &ie) {
				t.Fatalf("want InputError, got %v", err)
			}
			if ie.Problems[0].Path != c.path || !strings.Contains(ie.Problems[0].Message, c.want) {
				t.Errorf("got %+v, want %s / %s", ie.Problems, c.path, c.want)
			}
		})
	}
}

func TestResolveInputs_TotalSizeCap(t *testing.T) {
	var b strings.Builder
	b.WriteString("id: f\ninputs:\n")
	given := map[string]any{}
	for i := range 20 {
		fmt.Fprintf(&b, "  - {id: s%d, type: STRING}\n", i)
		given[fmt.Sprintf("s%d", i)] = strings.Repeat("x", maxInputValueBytes-2)
	}
	b.WriteString("tasks:\n  - {id: a, type: log, message: x}\n")
	_, err := ResolveInputs(mustParse(t, b.String()), given)
	if err == nil || !strings.Contains(err.Error(), "together") {
		t.Fatalf("got %v", err)
	}
}

func TestParse_InputDeclarations(t *testing.T) {
	refusals := map[string]string{
		"{id: a, type: NUMBER}":                 "type must be",
		"{id: a, type: FILE}":                   "not available yet",
		"{type: STRING}":                        "id is required",
		"{id: a-b, type: STRING}":               "letters, digits and underscores",
		"{id: a, type: INT, default: x}":        "default",
		"{id: a, type: STRING, colour: red}":    `unknown field "colour"`,
		"{id: a, type: STRING, required: yess}": "true or false",
	}
	for decl, want := range refusals {
		src := "id: f\ninputs:\n  - " + decl + "\ntasks:\n  - {id: t, type: log, message: x}\n"
		if got := problemsOf(t, src).Error(); !strings.Contains(got, want) {
			t.Errorf("%s: got %q, want %q", decl, got, want)
		}
	}
	dup := "id: f\ninputs:\n  - {id: a, type: STRING}\n  - {id: a, type: STRING}\ntasks:\n  - {id: t, type: log, message: x}\n"
	if got := problemsOf(t, dup).Error(); !strings.Contains(got, "duplicate input") {
		t.Errorf("duplicate: %s", got)
	}
}
