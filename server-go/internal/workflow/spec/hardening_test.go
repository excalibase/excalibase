package spec

import (
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"testing"
)

const oneTask = "id: f\ntasks:\n  - {id: a, type: log, message: x}\n"

func allocatedBy(f func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// A long key over many items must not cost a path per item.
func TestParse_WideValuesUnderLongKeysStayCheap(t *testing.T) {
	list := "[" + strings.Repeat("1,", 60000) + "1]"
	open, closing := "", ""
	for i := range 25 {
		open += fmt.Sprintf("{k%0126d: ", i)
		closing += "}"
	}
	for name, values := range map[string]string{
		"one huge key":   "{? " + strings.Repeat("k", 130000) + " : " + list + "}",
		"many long keys": open + list + closing,
	} {
		src := task("id: a\ntype: set\nvalues: " + values)
		if got := allocatedBy(func() { _, _ = Parse([]byte(src)) }); got > 150<<20 {
			t.Errorf("%s: allocated %d MiB", name, got>>20)
		}
	}
}

func TestParse_ProblemTextIsBounded(t *testing.T) {
	long := strings.Repeat("z", 100000)
	for _, p := range problemsOf(t, task("id: a\ntype: "+long)) {
		if len(p.Message) > maxProblemText+3 || len(p.Path) > maxProblemText+3 {
			t.Errorf("path %d, message %d bytes", len(p.Path), len(p.Message))
		}
	}
	got := problemsOf(t, task("id: a\ntype: set\nvalues: {"+strings.Repeat("k", maxKeyBytes+1)+": 1}")).Error()
	if !strings.Contains(got, "a key is longer than") {
		t.Errorf("long key: %s", got)
	}
}

func TestParse_KeysMustBeText(t *testing.T) {
	for _, values := range []string{"{? [a, b] : 1}", "{? {a: 1} : 2}", "{~: 1}"} {
		if got := problemsOf(t, task("id: a\ntype: set\nvalues: "+values)).Error(); !strings.Contains(got, "a key must be text") {
			t.Errorf("%s: %s", values, got)
		}
	}
}

func TestParse_TriggerFieldsThatWouldBeDroppedAreRefused(t *testing.T) {
	refusals := map[string]string{
		"{id: n, type: schedule, cron: '@daily', inputs: {a: 1}}":                "inputs apply to flow triggers only",
		"{id: n, type: webhook, inputs: {a: 1}}":                                 "inputs apply to flow triggers only",
		"{type: manual, inputs: {a: 1}}":                                         "inputs apply to flow triggers only",
		"{id: n, type: schedule, cron: '@daily', conditions: {workflow: other}}": "conditions apply to flow triggers only",
	}
	for trigger, want := range refusals {
		if got := problemsOf(t, oneTask+"triggers:\n  - "+trigger+"\n").Error(); !strings.Contains(got, want) {
			t.Errorf("%s: got %q", trigger, got)
		}
	}
}

func TestParse_TriggerBounds(t *testing.T) {
	src := oneTask + "triggers:\n" + strings.Repeat("  - {type: manual}\n", maxTriggers+1)
	if got := problemsOf(t, src).Error(); !strings.Contains(got, "at most 20 triggers") {
		t.Errorf("limit: %s", got)
	}
	dup := oneTask + "triggers:\n  - {id: h, type: webhook}\n  - {id: h, type: webhook}\n"
	if got := problemsOf(t, dup).Error(); !strings.Contains(got, "duplicate trigger id") {
		t.Errorf("duplicate: %s", got)
	}
	many := &Definition{Triggers: make([]Trigger, maxProblems+10)}
	if got := len(CheckRunnable(many).(Problems)); got != maxProblems {
		t.Errorf("CheckRunnable problems = %d", got)
	}
}

const exactLimit = "9007199254740991" // 2^53 - 1

func TestInputs_NumbersThatCannotBeKeptExactlyAreRefused(t *testing.T) {
	d := mustParse(t, inputFlow)
	for _, ok := range []map[string]any{
		{"name": "n", "count": exactLimit},
		{"name": "n", "count": float64(9007199254740991)},
		{"name": "n", "payload": `{"a":[9007199254740991,1.5,1e3]}`},
	} {
		if _, err := ResolveInputs(d, ok); err != nil {
			t.Errorf("%v: %v", ok, err)
		}
	}
	for _, bad := range []map[string]any{
		{"name": "n", "count": "9007199254740992"},
		{"name": "n", "count": 9007199254740993},
		{"name": "n", "count": float64(9007199254740992)},
		{"name": "n", "count": "-9223372036854775808"},
		{"name": "n", "ratio": 9223372036854775807},
		{"name": "n", "payload": `{"a":9007199254740993}`},
		{"name": "n", "payload": `[99999999999999999999]`},
		{"name": "n", "payload": map[string]any{"a": []any{float64(9007199254740992)}}},
		{"name": "n", "payload": `1 2`},
	} {
		if _, err := ResolveInputs(d, bad); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
	got, err := ResolveInputs(d, map[string]any{"name": "n", "payload": `{"a":2,"b":1.5}`})
	if err != nil || fmt.Sprintf("%#v", got["payload"]) != `map[string]interface {}{"a":2, "b":1.5}` {
		t.Errorf("json numbers: %#v %v", got["payload"], err)
	}
}

func TestParse_BigNumbersInTheYAMLAreRefused(t *testing.T) {
	for _, n := range []string{"9007199254740993", "9223372036854775807", "18446744073709551615", "99999999999999999999"} {
		if got := problemsOf(t, task("id: a\ntype: set\nvalues: {v: "+n+"}")).Error(); !strings.Contains(got, "cannot be kept exactly") {
			t.Errorf("%s: %s", n, got)
		}
	}
	mustParse(t, task("id: a\ntype: set\nvalues: {v: "+exactLimit+", w: 1.5e300}"))
}

func TestInputs_NullTextDoesNotSatisfyARequiredInput(t *testing.T) {
	d := mustParse(t, "id: f\ninputs:\n  - {id: p, type: JSON, required: true}\ntasks:\n  - {id: a, type: log, message: x}\n")
	if _, err := ResolveInputs(d, map[string]any{"p": "null"}); err == nil {
		t.Fatal("null accepted")
	}
}

func TestParse_Boundaries(t *testing.T) {
	mustParse(t, task("id: a\ntype: log\nmessage: x\ntimeout: 24h")+"timeout: 168h\n")
	if got := problemsOf(t, oneTask+"timeout: 169h\n").Error(); !strings.Contains(got, "timeout") {
		t.Errorf("run timeout: %s", got)
	}
	if got := problemsOf(t, oneTask+"timeout: 1500ms\n").Error(); !strings.Contains(got, "whole seconds") {
		t.Errorf("fraction of a second: %s", got)
	}

	// The innermost of 29 lists is 32 levels down.
	nested := func(n int) string {
		return task("id: a\ntype: set\nvalues: {v: " + strings.Repeat("[", n) + strings.Repeat("]", n) + "}")
	}
	mustParse(t, nested(29))
	if got := problemsOf(t, nested(30)).Error(); !strings.Contains(got, "nested") {
		t.Errorf("depth 33: %s", got)
	}

	var inputs strings.Builder
	for i := range maxInputs + 1 {
		fmt.Fprintf(&inputs, "  - {id: i%d, type: STRING}\n", i)
	}
	if got := problemsOf(t, oneTask+"inputs:\n"+inputs.String()).Error(); !strings.Contains(got, "at most 100 inputs") {
		t.Errorf("inputs: %s", got)
	}

	var tasks strings.Builder
	tasks.WriteString("id: f\ntasks:\n")
	for i := range MaxTasks {
		fmt.Fprintf(&tasks, "  - {id: t%d, type: log, message: x}\n", i)
	}
	mustParse(t, tasks.String())
	if got := problemsOf(t, tasks.String()+"errors:\n  - {id: h, type: log, message: x}\n").Error(); !strings.Contains(got, "at most 200 tasks") {
		t.Errorf("handlers count: %s", got)
	}

	// 5+10+20+40 minutes of doubling is past the hour; four waits of 5 are not.
	retry := "id: a\ntype: log\nmessage: x\nretry: {max_attempts: 5, delay: 5m, backoff: "
	mustParse(t, task(retry+"constant}"))
	if got := problemsOf(t, task(retry+"exponential}")).Error(); !strings.Contains(got, "total retry delay") {
		t.Errorf("doubling: %s", got)
	}
}

// Once the problem list is full, no more paths are written out.
func TestParse_ManyBadValuesStayCheap(t *testing.T) {
	open, closing := "", ""
	for i := range 25 {
		open += fmt.Sprintf("{k%0126d: ", i)
		closing += "}"
	}
	for name, bad := range map[string]string{"not a number": ".nan", "too large": "9007199254740993", "repeated key": "{a: 1, a: 1}"} {
		src := task("id: a\ntype: set\nvalues: " + open + "[" + strings.Repeat(bad+",", 15000) + "1]" + closing)
		if got := allocatedBy(func() { _, _ = Parse([]byte(src)) }); got > 150<<20 {
			t.Errorf("%s: allocated %d MiB", name, got>>20)
		}
	}
}

// A default that is a JSON string is stored as that string, not parsed again.
func TestInputs_JSONDefaultIsParsedOnce(t *testing.T) {
	for given, want := range map[string]string{`'"abc"'`: `"abc"`, `'"123"'`: `"123"`, `'"null"'`: `"null"`, `'{"a": 1}'`: `{"a":1}`, `'[1]'`: `[1]`} {
		def, err := Parse([]byte(oneTask + "inputs:\n  - {id: j, type: JSON, default: " + given + "}\n"))
		if err != nil {
			t.Fatalf("%s: %v", given, err)
		}
		compiled, err := json.Marshal(def)
		if err != nil {
			t.Fatal(err)
		}
		var stored Definition
		if err := json.Unmarshal(compiled, &stored); err != nil {
			t.Fatal(err)
		}
		got, err := ResolveInputs(&stored, nil)
		if err != nil {
			t.Fatalf("%s: %v", given, err)
		}
		if encoded, _ := json.Marshal(got["j"]); string(encoded) != want {
			t.Errorf("%s: got %s", given, encoded)
		}
	}
}

func TestInputs_ALargeNumberInJSONSaysSo(t *testing.T) {
	def := &Definition{Inputs: []Input{{ID: "j", Type: InputJSON}}}
	for _, given := range []any{`{"a": 1e20}`, map[string]any{"a": 1e20}} {
		_, err := ResolveInputs(def, map[string]any{"j": given})
		if err == nil || !strings.Contains(err.Error(), "cannot be kept exactly") {
			t.Errorf("%v: %v", given, err)
		}
	}
	for _, given := range []any{"{", "null"} {
		if _, err := ResolveInputs(def, map[string]any{"j": given}); err == nil || !strings.Contains(err.Error(), "must be a JSON value") {
			t.Errorf("%v: %v", given, err)
		}
	}
}

func TestParse_AnEmptyKeyIsNotAListIndex(t *testing.T) {
	got := problemsOf(t, task(`id: a
type: set
values: {"": .nan}`))
	if strings.HasSuffix(got[0].Path, "[0]") || !strings.HasSuffix(got[0].Path, "values.") {
		t.Errorf("path %q", got[0].Path)
	}
}

func TestParse_ALongPathIsCut(t *testing.T) {
	key := strings.Repeat("k", maxKeyBytes)
	got := problemsOf(t, task("id: a\ntype: set\nvalues: {"+key+": {"+key+": {"+key+": .nan}}}"))
	if n := len(got[0].Path); n > maxProblemText+3 || !strings.HasSuffix(got[0].Path, "...") {
		t.Errorf("path of %d bytes", n)
	}
}
