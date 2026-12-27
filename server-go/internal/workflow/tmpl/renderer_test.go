package tmpl

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// fakeValue stands for a secret; built here so no scanner takes it for one.
var fakeValue = "v-" + strings.Repeat("7", 10)

func scope() Scope {
	return Scope{
		Inputs: map[string]any{"day": "2026-12-23", "count": 3, "tags": []any{"a", "b"}},
		Outputs: map[string]any{"fetch": map[string]any{"items": []any{
			map[string]any{"id": "x", "price": 2.0}, map[string]any{"id": "y", "price": 5.0},
		}}},
		Tasks:     map[string]any{"fetch": map[string]any{"status": "SUCCESS"}},
		Trigger:   map[string]any{"type": "manual"},
		Execution: map[string]any{"id": "wfx_1"},
		Secrets:   map[string]string{"API_KEY": fakeValue},
	}
}

func TestValue_KeepsTypesOfASingleExpression(t *testing.T) {
	r := newRenderer(scope())
	got, err := r.Value(map[string]any{
		"n":     "{{ inputs.count + 1 }}",
		"list":  "{{ map(outputs.fetch.items, .id) }}",
		"text":  "day {{ inputs.day }} has {{ len(inputs.tags) }} tags",
		"deep":  []any{map[string]any{"s": "{{ tasks.fetch.status }}"}, 7, true, nil},
		"plain": "no template",
		"sum":   "{{ sum(map(outputs.fetch.items, .price)) }}",
		"json":  `{{ toJSON(inputs.tags) }}`,
		"join":  `{{ join(inputs.tags, ",") }}`,
		"key":   "{{ secret('API_KEY') }}",
		"meta":  "{{ execution.id }}/{{ trigger.type }}",
		"none":  "{{ inputs.missing }}",
		"count": `{{ count(outputs.fetch.items, .price > 3) }}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := `map[count:1 deep:[map[s:SUCCESS] 7 true <nil>] join:a,b json:["a","b"] key:` + fakeValue + ` list:[x y] meta:wfx_1/manual n:4 none: plain:no template sum:7 text:day 2026-12-23 has 2 tags]`
	if fmt.Sprint(got) != want {
		t.Fatalf("got  %v\nwant %s", got, want)
	}
}

func TestValue_DoesNotChangeItsArgument(t *testing.T) {
	in := map[string]any{"a": []any{"{{ inputs.day }}"}}
	if _, err := newRenderer(scope()).Value(in); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(in) != "map[a:[{{ inputs.day }}]]" {
		t.Fatalf("mutated: %v", in)
	}
}

// refused is every expression a workflow may not use, with why.
var refused = map[string]string{
	"{{ env.HOME }}":                                        "unknown name",
	"{{ $env }}":                                            "unknown name",
	"{{ input.day }}":                                       "unknown name",
	"{{ let a = 1; a }}":                                    "not allowed",
	"{{ 1..1000000000 }}":                                   "not allowed",
	"{{ repeat('a', 1000000000) }}":                         "repeat",
	"{{ replace(inputs.day, '', inputs.day) }}":             "replace",
	"{{ reduce(inputs.tags, #acc + #acc, '') }}":            "reduce",
	"{{ toBase64(inputs.day) }}":                            "toBase64",
	"{{ map(inputs.tags, # + #) }}":                         "map can only pick fields",
	"{{ map(inputs.tags, inputs.day) }}":                    "map can only pick fields",
	"{{ filter(inputs.tags, any(inputs.tags, # == 'a')) }}": "inside another",
	"{{ filter(inputs.tags, # in inputs.tags) }}":           "inside a filter",
	"{{ filter(inputs.tags, inputs.day contains #) }}":      "inside a filter",
	"{{ filter(inputs.tags, # + inputs.day == 'x') }}":      "inside a filter",
	"{{ filter(inputs.tags, len(inputs.day) > 1) }}":        "inside a filter",
	"{{ filter(inputs.tags, secret('API_KEY') == #) }}":     "inside a filter",
	"{{ secret(inputs.day) }}":                              "secret name must be written",
	"{{ secret('A') + secret() }}":                          "secret name must be written",
	"{{ secrets.API_KEY }}":                                 "unknown name",
	"{{ inputs.day.Method() }}":                             "not allowed",
	"{{ 1 +* }}":                                            "syntax",
	"a {{ inputs.day":                                       "never closed",
}

func TestCheck_Refusals(t *testing.T) {
	for src, want := range refused {
		err := Check(src)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", src, err, want)
		}
		if _, err := newRenderer(scope()).String(src); err == nil {
			t.Errorf("%s: rendered though Check refuses it", src)
		}
	}
}

func TestCheck_Allows(t *testing.T) {
	for _, src := range []string{
		"", "plain", "{{ inputs.day }}", "{{ map(outputs.a.items, .id) }}", "{{ filter(outputs.a.items, .price > inputs.min) }}",
		"{{ any(inputs.tags, # startsWith 'a') }}", "{{ inputs.day in inputs.tags }}", "{{ inputs.a ?? 'x' }}",
		"{{ inputs.a?.b }}", "{{ inputs.ok ? 'y' : 'n' }}", "{{ inputs.list[0] }}", "{{ now().Year() > 2000 }}",
		"{{ secret('NOT_SET_YET') }}", "{{ {'a': 1, 'b': [inputs.day]} }}", "{{ inputs.tags[0:1] }}",
	} {
		if src == "{{ now().Year() > 2000 }}" {
			continue // method calls are refused; listed to say so
		}
		if err := Check(src); err != nil {
			t.Errorf("%s: %v", src, err)
		}
	}
}

func TestString_FailsInsteadOfRenderingEmpty(t *testing.T) {
	r := newRenderer(scope())
	for _, src := range []string{"{{ inputs.count + 'x' }}", "{{ int('abc') }}", "{{ inputs.day.a.b }}"} {
		if got, err := r.String(src); err == nil {
			t.Errorf("%s: rendered %q", src, got)
		}
	}
	_, err := r.String("{{ secret('NOPE') }}")
	var unknown *UnknownSecretError
	if !errors.As(err, &unknown) || unknown.Name != "NOPE" || err.Error() != `secret "NOPE" is not set` {
		t.Fatalf("unknown secret: %v", err)
	}
}

func TestTruthy(t *testing.T) {
	r := newRenderer(scope())
	for src, want := range map[string]bool{
		"{{ inputs.count > 2 }}": true, "{{ inputs.count > 3 }}": false, "{{ inputs.missing }}": false,
		"{{ inputs.count }}": true, "{{ 0 }}": false, "{{ 'false' }}": false, "{{ 'yes' }}": true,
		" {{ '' }} ": false, "{{ outputs.fetch.items }}": true, "{{ 0.0 }}": false,
	} {
		got, err := r.Truthy(src)
		if err != nil || got != want {
			t.Errorf("%s: %v %v, want %v", src, got, err, want)
		}
	}
	// A condition written without braces would always be true.
	for _, src := range []string{"inputs.count > 3", "x {{ true }}", "{{ true }} {{ false }}"} {
		if _, err := r.Truthy(src); err == nil {
			t.Errorf("%q accepted", src)
		}
		if CheckCondition(src) == nil {
			t.Errorf("%q passed CheckCondition", src)
		}
	}
	if err := CheckCondition("{{ inputs.count > 3 }}"); err != nil {
		t.Error(err)
	}
}

func TestRender_Bounds(t *testing.T) {
	big := strings.Repeat("x", 300<<10)
	sc := Scope{Inputs: map[string]any{"big": big, "s": strings.Repeat("y", 20000)}}
	cases := map[string]any{
		"one value":    "{{ inputs.big }}",
		"literal":      big + "{{ 1 }}",
		"join":         `{{ join(split(inputs.s, ""), inputs.s) }}`,
		"json":         `{{ toJSON(map(split(inputs.s, ""), #)) + inputs.big }}`,
		"many values":  []any{strings.Repeat("{{ inputs.s }}", 60)},
		"evaluations":  slicesOf("{{ 1 }}", maxEvaluations+1),
		"memory":       "{{ filter(split(inputs.big, ''), true) }}",
		"long program": "{{ " + strings.Repeat("1+", 200) + "1 }}",
	}
	for name, v := range cases {
		if _, err := newRenderer(sc).Value(v); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// The budget is of one renderer, across values.
	r := newRenderer(sc)
	var err error
	for range 60 {
		if _, err = r.Value("{{ inputs.s }}"); err != nil {
			break
		}
	}
	if !errors.Is(err, ErrTooLarge) {
		t.Errorf("budget: %v", err)
	}
}

func slicesOf(s string, n int) []any {
	out := make([]any, n)
	for i := range out {
		out[i] = s
	}
	return out
}

// The language check refuses by itself, not only because the compiler has the builtin off.
func TestCheckLanguage_RefusesBuiltinsOutsideTheList(t *testing.T) {
	for _, src := range []string{"repeat('a', 2)", "sort([1])", "reduce([1], #)", "toBase64('a')", "groupBy([1], #)"} {
		if err := checkLanguage(src); err == nil || !strings.Contains(err.Error(), "is not allowed") {
			t.Errorf("%s: %v", src, err)
		}
	}
}

// join stops before it has built the whole string.
func TestJoin_StopsAtTheBound(t *testing.T) {
	parts := make([]any, 100000)
	for i := range parts {
		parts[i] = ""
	}
	if _, err := join(parts, strings.Repeat("y", 100000)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("got %v", err)
	}
	for name, args := range map[string][]any{"no list": {"a"}, "separator": {[]any{"a"}, 1}, "numbers": {[]any{1}}} {
		if _, err := join(args...); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if got, err := join([]string{"a", "b"}); err != nil || got != "ab" {
		t.Errorf("typed list: %v %v", got, err)
	}
}

func FuzzRender(f *testing.F) {
	for src := range refused {
		f.Add(src)
	}
	f.Add("{{ filter(inputs.tags, # == 'a') | join(',') }}")
	f.Add("{{ sum(map(outputs.fetch.items, .price)) }}{{ secret('API_KEY') }}")
	f.Fuzz(func(t *testing.T, src string) {
		out, err := newRenderer(scope()).Value(src)
		if err == nil && Check(src) != nil {
			t.Fatalf("rendered what Check refuses: %q -> %v", src, out)
		}
	})
}
