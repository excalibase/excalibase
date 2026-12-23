package spec

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

const validFlow = `id: nightly-report
name: Nightly report
description: example
max_concurrent: 1
concurrency_strategy: queue
timeout: 1h
inputs:
  - id: day
    type: DATE
    required: true
tasks:
  - id: hello
    type: log
    message: "report for {{ inputs.day }}"
  - id: prepare
    type: set
    depends_on: hello
    values:
      day: "{{ inputs.day }}"
      count: 3
    retry:
      max_attempts: 3
      delay: 5s
      backoff: exponential
      max_delay: 1m
      jitter: true
    timeout: 30s
    allow_failure: true
  - id: check
    type: if
    depends_on: [prepare]
    condition: "{{ outputs.prepare.count > 0 }}"
    then: [yes_step]
    else: [no_step]
  - id: yes_step
    type: log
    message: yes
    depends_on: [check]
  - id: no_step
    type: fail
    message: nothing to do
    depends_on: [check]
    run_if: "{{ inputs.day != '' }}"
  - id: pick
    type: switch
    depends_on: [yes_step, no_step]
    value: "{{ inputs.day }}"
    cases:
      "2026-01-01": [newyear]
    default: [pause]
  - id: newyear
    type: log
    message: happy
    depends_on: [pick]
  - id: pause
    type: sleep
    duration: 5m
    depends_on: [pick]
errors:
  - id: notify
    type: log
    message: "failed: {{ execution.error }}"
`

func mustParse(t *testing.T, src string) *Definition {
	t.Helper()
	d, err := Parse([]byte(src))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return d
}

func problemsOf(t *testing.T, src string) Problems {
	t.Helper()
	_, err := Parse([]byte(src))
	var p Problems
	if !errors.As(err, &p) {
		t.Fatalf("want Problems, got %v", err)
	}
	return p
}

func TestParse_ValidFlow(t *testing.T) {
	d := mustParse(t, validFlow)
	if d.ID != "nightly-report" || d.Name != "Nightly report" || d.MaxConcurrent != 1 ||
		d.ConcurrencyStrategy != StrategyQueue || d.TimeoutSeconds != 3600 {
		t.Fatalf("header: %+v", d)
	}
	if len(d.Tasks) != 8 || len(d.Errors) != 1 || len(d.Inputs) != 1 {
		t.Fatalf("counts: tasks=%d errors=%d inputs=%d", len(d.Tasks), len(d.Errors), len(d.Inputs))
	}
	prepare := d.Tasks[1]
	if prepare.Key != "prepare" || prepare.Type != TypeSet || len(prepare.DependsOn) != 1 || prepare.DependsOn[0] != "hello" {
		t.Fatalf("prepare: %+v", prepare)
	}
	want := Retry{MaxAttempts: 3, DelayMs: 5000, Backoff: BackoffExponential, MaxDelayMs: 60000, Jitter: true}
	if prepare.Retry == nil || *prepare.Retry != want || prepare.TimeoutSeconds != 30 || !prepare.AllowFailure {
		t.Fatalf("limits: %+v %+v", prepare, prepare.Retry)
	}
	if got := fmt.Sprint(d.Tasks[2].Branches); got != "map[false:[no_step] true:[yes_step]]" {
		t.Errorf("if branches: %s", got)
	}
	if got := fmt.Sprint(d.Tasks[5].Branches); got != "map[2026-01-01:[newyear] default:[pause]]" {
		t.Errorf("switch branches: %s", got)
	}
	if d.Tasks[7].Props["seconds"] != 300 {
		t.Errorf("sleep seconds: %#v", d.Tasks[7].Props)
	}
	if _, has := d.Tasks[2].Props["then"]; has {
		t.Errorf("branch lists belong to Branches, not Props: %v", d.Tasks[2].Props)
	}
}

// task wraps one task body in the smallest flow.
func task(body string) string {
	return "id: f\ntasks:\n  - " + strings.ReplaceAll(body, "\n", "\n    ") + "\n"
}

func TestParse_Refusals(t *testing.T) {
	cases := []struct{ name, src, want string }{
		{"empty", "", "empty"},
		{"not a mapping", "- a\n- b\n", "mapping"},
		{"two documents", "id: a\ntasks: []\n---\nid: b\n", "one YAML document"},
		{"alias", "id: f\nx: &a [1]\ny: *a\n", "aliases"},
		{"duplicate key", "id: f\nid: g\ntasks: []\n", `key "id" appears twice`},
		{"unknown field", "id: f\nflows: 1\ntasks: []\n", `unknown field "flows"`},
		{"missing id", "tasks:\n  - {id: a, type: log, message: x}\n", "id is required"},
		{"bad slug", "id: Has Space\ntasks:\n  - {id: a, type: log, message: x}\n", "id must be"},
		{"no tasks", "id: f\ntasks: []\n", "at least one task"},
		{"task without id", task("type: log\nmessage: x"), "id is required"},
		{"bad task key", task("id: my-task\ntype: log\nmessage: x"), "letters, digits and underscores"},
		{"duplicate task", "id: f\ntasks:\n  - {id: a, type: log, message: x}\n  - {id: a, type: log, message: x}\n", `duplicate task id "a"`},
		{"handler duplicates task", task("id: a\ntype: log\nmessage: x") + "errors:\n  - {id: a, type: log, message: x}\n", `duplicate task id "a"`},
		{"no type", task("id: a\nmessage: x"), "type is required"},
		{"removed step", task("id: a\ntype: util.env"), `step type "util.env" is not available`},
		{"for_each", task("id: a\ntype: log\nmessage: x\nfor_each: \"{{ 1 }}\""), "for_each is not available"},
		{"unknown property", task("id: a\ntype: log\nmessage: x\ncolour: red"), `unknown field "colour"`},
		{"missing property", task("id: a\ntype: log"), "message is required"},
		{"unknown dep", task("id: a\ntype: log\nmessage: x\ndepends_on: [b]"), `unknown task "b"`},
		{"self cycle", task("id: a\ntype: log\nmessage: x\ndepends_on: [a]"), "cycle"},
		{"cycle", "id: f\ntasks:\n  - {id: a, type: log, message: x, depends_on: b}\n  - {id: b, type: log, message: x, depends_on: a}\n", "cycle"},
		{"handler depends_on", task("id: a\ntype: log\nmessage: x") + "errors:\n  - {id: h, type: log, message: x, depends_on: a}\n", "error handler"},
		{"handler if", task("id: a\ntype: log\nmessage: x") + "errors:\n  - {id: h, type: if, condition: x, then: [a]}\n", "error handler"},
		{"set not a map", task("id: a\ntype: set\nvalues: 1"), "values must be a mapping"},
		{"set empty", task("id: a\ntype: set\nvalues: {}"), "values must not be empty"},
		{"timeout zero", task("id: a\ntype: log\nmessage: x\ntimeout: 0s"), "timeout"},
		{"timeout too long", task("id: a\ntype: log\nmessage: x\ntimeout: 25h"), "timeout"},
		{"timeout garbage", task("id: a\ntype: log\nmessage: x\ntimeout: soon"), "timeout"},
		{"retry attempts", task("id: a\ntype: log\nmessage: x\nretry: {max_attempts: 51}"), "max_attempts"},
		{"retry backoff", task("id: a\ntype: log\nmessage: x\nretry: {max_attempts: 2, backoff: linear}"), "backoff"},
		{"retry unknown", task("id: a\ntype: log\nmessage: x\nretry: {max_attempts: 2, delay_ms: 5}"), `unknown field "delay_ms"`},
		{"retry total delay", task("id: a\ntype: log\nmessage: x\nretry: {max_attempts: 50, delay: 5m}"), "total retry delay"},
		{"allow_failure not bool", task("id: a\ntype: log\nmessage: x\nallow_failure: maybe"), "true or false"},
		{"sleep too long", task("id: a\ntype: sleep\nduration: 1000h"), "duration"},
		{"if without branches", task("id: a\ntype: if\ncondition: x"), "then"},
		{"branch unknown", task("id: a\ntype: if\ncondition: x\nthen: [b]"), `unknown task "b"`},
		{"branch without dep", "id: f\ntasks:\n  - {id: a, type: if, condition: x, then: [b]}\n  - {id: b, type: log, message: x}\n", "must depend on"},
		{"branch twice", "id: f\ntasks:\n  - {id: a, type: if, condition: x, then: [b], else: [b]}\n  - {id: b, type: log, message: x, depends_on: a}\n", "more than one branch"},
		{"switch default case", "id: f\ntasks:\n  - {id: a, type: switch, value: x, cases: {default: [b]}}\n  - {id: b, type: log, message: x, depends_on: a}\n", `use the default: list`},
		{"bad concurrency", "id: f\nconcurrency_strategy: wait\ntasks:\n  - {id: a, type: log, message: x}\n", "concurrency_strategy"},
		{"negative concurrency", "id: f\nmax_concurrent: -1\ntasks:\n  - {id: a, type: log, message: x}\n", "max_concurrent"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := problemsOf(t, c.src).Error()
			if !strings.Contains(got, c.want) {
				t.Errorf("got %q, want it to contain %q", got, c.want)
			}
		})
	}
}

func TestParse_ProblemsCarryLineAndPath(t *testing.T) {
	p := problemsOf(t, "id: f\ntasks:\n  - id: a\n    type: log\n    message: x\n    colour: red\n")
	if len(p) != 1 || p[0].Line != 6 || p[0].Path != "tasks[0].colour" {
		t.Fatalf("got %+v", p)
	}
}

func TestParse_ReportsEveryProblemButCapped(t *testing.T) {
	var b strings.Builder
	b.WriteString("id: f\ntasks:\n")
	for i := range MaxTasks {
		fmt.Fprintf(&b, "  - {id: t%d, type: nope}\n", i)
	}
	if got := len(problemsOf(t, b.String())); got != maxProblems {
		t.Fatalf("problems=%d want %d", got, maxProblems)
	}
}

func TestParse_Limits(t *testing.T) {
	big := task("id: a\ntype: log\nmessage: x") + "description: " + strings.Repeat("x", MaxSourceBytes)
	if got := problemsOf(t, big).Error(); !strings.Contains(got, "larger than") {
		t.Errorf("size: %s", got)
	}
	var b strings.Builder
	b.WriteString("id: f\ntasks:\n")
	for i := range MaxTasks + 1 {
		fmt.Fprintf(&b, "  - {id: t%d, type: log, message: x}\n", i)
	}
	if got := problemsOf(t, b.String()).Error(); !strings.Contains(got, "at most 200 tasks") {
		t.Errorf("tasks: %s", got)
	}
	deep := task("id: a\ntype: set\nvalues: {v: " + strings.Repeat("[", 100) + strings.Repeat("]", 100) + "}")
	if got := problemsOf(t, deep).Error(); !strings.Contains(got, "nested") {
		t.Errorf("depth: %s", got)
	}
}

func TestParse_ListsAreBounded(t *testing.T) {
	long := "[" + strings.Repeat("a,", MaxTasks) + "a]"
	for name, src := range map[string]string{
		"depends_on": task("id: a\ntype: log\nmessage: x\ndepends_on: " + long),
		"branch":     task("id: a\ntype: if\ncondition: x\nthen: " + long),
	} {
		if got := problemsOf(t, src).Error(); !strings.Contains(got, "names at most 200") {
			t.Errorf("%s: %s", name, got)
		}
	}
	var cases strings.Builder
	for i := range MaxTasks + 1 {
		fmt.Fprintf(&cases, "c%d: [], ", i)
	}
	src := task("id: a\ntype: switch\nvalue: x\ncases: {" + cases.String() + "}")
	if got := problemsOf(t, src).Error(); !strings.Contains(got, "at most 200 cases") {
		t.Errorf("cases: %s", got)
	}
}

func TestParse_Triggers(t *testing.T) {
	head := task("id: a\ntype: log\nmessage: x") + "triggers:\n"
	d := mustParse(t, head+
		"  - {id: nightly, type: schedule, cron: '0 2 * * *', timezone: Asia/Ho_Chi_Minh, recover_missed: all}\n"+
		"  - {id: hook, type: webhook}\n"+
		"  - {id: after, type: flow, conditions: {workflow: etl, states: [SUCCESS, WARNING]}, inputs: {day: x}}\n"+
		"  - {type: manual}\n")
	if len(d.Triggers) != 4 || d.Triggers[0].RecoverMissed != "all" || d.Triggers[2].Workflow != "etl" {
		t.Fatalf("triggers: %+v", d.Triggers)
	}
	if got := mustParse(t, head+"  - {id: n, type: schedule, cron: '@daily'}\n").Triggers[0].RecoverMissed; got != "last" {
		t.Errorf("recover_missed default = %q, want last", got)
	}
	refusals := map[string]string{
		"{id: n, type: schedule, cron: '* * *'}":                         "five fields",
		"{id: n, type: schedule, cron: '0 2 * * *', timezone: Local}":    "timezone",
		"{id: n, type: schedule, cron: '0 2 * * *', timezone: No/Pe}":    "timezone",
		"{type: schedule, cron: '0 2 * * *'}":                            "id is required",
		"{id: n, type: webhook, key: abc}":                               `unknown field "key"`,
		"{id: n, type: event}":                                           "trigger type",
		"{id: n, type: flow}":                                            "conditions.workflow",
		"{id: n, type: flow, conditions: {workflow: e, states: [DONE]}}": "state",
		"{id: n, type: webhook, cron: '0 2 * * *'}":                      "schedule triggers only",
	}
	for trigger, want := range refusals {
		if got := problemsOf(t, head+"  - "+trigger+"\n").Error(); !strings.Contains(got, want) {
			t.Errorf("%s: got %q, want %q", trigger, got, want)
		}
	}
}

func TestCheckRunnable_RefusesTriggersThatWouldNeverFire(t *testing.T) {
	manual := task("id: a\ntype: log\nmessage: x") + "triggers:\n  - {type: manual}\n"
	if err := CheckRunnable(mustParse(t, manual)); err != nil {
		t.Fatalf("manual: %v", err)
	}
	daily := task("id: a\ntype: log\nmessage: x") + "triggers:\n  - {id: d, type: schedule, cron: \"@daily\"}\n"
	if err := CheckRunnable(mustParse(t, daily)); err != nil {
		t.Fatalf("schedule: %v", err)
	}
	hook := task("id: a\ntype: log\nmessage: x") + "triggers:\n  - {id: h, type: webhook}\n"
	var p Problems
	if err := CheckRunnable(mustParse(t, hook)); !errors.As(err, &p) || !strings.Contains(p.Error(), "not available yet") {
		t.Fatalf("webhook: %v", err)
	}
}

func FuzzParse(f *testing.F) {
	f.Add(validFlow)
	f.Add(task("id: a\ntype: switch\nvalue: x\ncases: {y: [a]}"))
	f.Add("id: f\ntasks: [[[[")
	f.Fuzz(func(t *testing.T, src string) {
		d, err := Parse([]byte(src))
		if (d == nil) == (err == nil) {
			t.Fatalf("exactly one of definition and error: %v %v", d, err)
		}
	})
}
