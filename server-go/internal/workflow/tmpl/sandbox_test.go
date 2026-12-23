package tmpl

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

var workerPath string

// TestMain builds the real worker: the race detector's memory would not fit
// under its limit, and this is the binary the image ships.
func TestMain(m *testing.M) {
	os.Exit(func() int {
		dir, err := os.MkdirTemp("", "wfeval")
		if err != nil {
			panic(err)
		}
		defer os.RemoveAll(dir)
		workerPath = filepath.Join(dir, "excalibase-wfeval")
		build := exec.Command("go", "build", "-o", workerPath, "github.com/excalibase/provisioning-poc/cmd/wfeval")
		if out, err := build.CombinedOutput(); err != nil {
			panic(string(out))
		}
		return m.Run()
	}())
}

func sandbox(o Options) *Sandbox {
	if o.Path == "" {
		o.Path = workerPath
	}
	return NewSandbox(o)
}

func run(t *testing.T, s *Sandbox, sc Scope, items ...Item) (Reply, error) {
	t.Helper()
	return s.Run(context.Background(), Job{Scope: sc, Items: items})
}

func value(src any) Item       { return Item{Kind: KindValue, Source: src} }
func gate(src string) Item     { return Item{Kind: KindCondition, Source: src, Gate: true} }
func textItem(src string) Item { return Item{Kind: KindText, Source: src} }

func TestSandbox_EvaluatesAJobInAChild(t *testing.T) {
	got, err := run(t, sandbox(Options{}), scope(),
		gate("{{ inputs.count > 2 }}"),
		textItem("day {{ inputs.day }} {{ secret('API_KEY') }}"),
		value(map[string]any{"ids": "{{ map(outputs.fetch.items, .id) }}", "n": "{{ inputs.count }}"}),
		Item{Kind: KindCondition, Source: "{{ false }}"},
	)
	if err != nil || got.Error != "" || got.Stopped {
		t.Fatalf("%v %+v", err, got)
	}
	want := "[true day 2026-12-23 " + fakeValue + " map[ids:[x y] n:3] false]"
	if fmt.Sprint(got.Values) != want {
		t.Fatalf("got %v", got.Values)
	}
}

func TestSandbox_AClosedGateEvaluatesNothingElse(t *testing.T) {
	got, err := run(t, sandbox(Options{}), scope(), gate("{{ false }}"), textItem("{{ secret('NOPE') }}"))
	if err != nil || !got.Stopped || got.Error != "" || len(got.Values) != 1 {
		t.Fatalf("%v %+v", err, got)
	}
}

func TestSandbox_AFailedItemIsReported(t *testing.T) {
	got, err := run(t, sandbox(Options{}), scope(), textItem("ok"), textItem("{{ secret('NOPE') }}"))
	if err != nil || got.Failed != 1 || got.Error != `secret "NOPE" is not set` {
		t.Fatalf("%v %+v", err, got)
	}
}

// Each of these ran the server out of memory or for many seconds in-process.
func TestSandbox_HostileExpressionsCostOnlyTheChild(t *testing.T) {
	big := Scope{Inputs: map[string]any{"s": strings.Repeat("a", 255<<10), "u": strings.Repeat("a", 255<<10)}}
	nested := "{{ len(" + strings.Repeat("toJSON(", 30) + `"\\"` + strings.Repeat(")", 30) + ") }}"
	got, err := run(t, sandbox(Options{}), big, value(nested))
	if err != nil || !strings.Contains(got.Error, "too much data") {
		t.Errorf("nested toJSON: %v %+v", err, got)
	}

	lists := "{{ len([" + strings.Repeat("split(inputs.s,''),", 18) + "1]) }}"
	if _, err := run(t, sandbox(Options{MemoryBytes: 48 << 20}), big, value(lists)); !errors.Is(err, ErrTooCostly) {
		t.Errorf("memory: %v", err)
	}

	for name, src := range map[string]string{
		"regexp": "{{ inputs.s matches '(a?){1000}b' }}",
		"loop":   "{{ len(filter(split(inputs.s,''), inputs.s == inputs.u && inputs.u == inputs.s && inputs.s == inputs.u && inputs.u == inputs.s)) }}",
	} {
		start := time.Now()
		_, err := run(t, sandbox(Options{EvalTimeout: 200 * time.Millisecond}), big, value(src))
		if !errors.Is(err, ErrTooSlow) || time.Since(start) > 3*time.Second {
			t.Errorf("%s: %v after %v", name, err, time.Since(start))
		}
	}
}

func TestSandbox_TheWholeTaskHasALimit(t *testing.T) {
	sc := Scope{Inputs: map[string]any{"s": strings.Repeat("a", 60<<10)}}
	items := make([]any, 400)
	for i := range items {
		items[i] = "{{ inputs.s matches '(a?){20}b' }}"
	}
	start := time.Now()
	_, err := run(t, sandbox(Options{TaskTimeout: 100 * time.Millisecond}), sc, value(items))
	// Under a second: before the child's own timer, so it is the server that killed it.
	if !errors.Is(err, ErrTooSlow) || time.Since(start) > 900*time.Millisecond {
		t.Fatalf("%v after %v", err, time.Since(start))
	}
}

func TestSandbox_AChildThatCannotStartIsNotTheTasksFault(t *testing.T) {
	_, err := run(t, sandbox(Options{Path: "/nonexistent/wfeval"}), Scope{}, textItem("{{ 1 }}"))
	if !errors.Is(err, ErrSandboxUnavailable) {
		t.Fatal(err)
	}
}

func TestSandbox_RunsOnlySoManyAtOnce(t *testing.T) {
	s := sandbox(Options{Concurrency: 1})
	s.slots <- struct{}{} // another task holds the only slot
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := s.Run(ctx, Job{}); !errors.Is(err, ErrSandboxUnavailable) {
		t.Fatal(err)
	}
	<-s.slots
	var wg sync.WaitGroup
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.Run(context.Background(), Job{Items: []Item{textItem("{{ 1 }}")}}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
}

func TestSandbox_SendsOnlyWhatTheTemplatesName(t *testing.T) {
	sc := Scope{
		Secrets: map[string]string{"A": "1", "B": "2"},
		Outputs: map[string]any{"x": 1, "y": 2},
		Tasks:   map[string]any{"x": 1, "y": 2},
	}
	got := narrow(sc, []Item{textItem("{{ secret('A') }} {{ outputs.x }} {{ tasks['y'].status }}")})
	if fmt.Sprint(got.Secrets, got.Outputs, got.Tasks) != "map[A:1] map[x:1] map[y:2]" {
		t.Fatalf("%v %v %v", got.Secrets, got.Outputs, got.Tasks)
	}
	// A task chosen while running needs every output.
	got = narrow(sc, []Item{value(map[string]any{"a": []any{"{{ outputs[inputs.which] }}"}})})
	if len(got.Outputs) != 2 || len(got.Secrets) != 0 {
		t.Fatalf("%v %v", got.Secrets, got.Outputs)
	}
}

func TestSandbox_ChildHasNoEnvironment(t *testing.T) {
	t.Setenv("PLATFORM_DB_URL", "postgres://secret")
	cmd := sandbox(Options{}).command(context.Background())
	for _, e := range cmd.Env {
		if !strings.HasPrefix(e, "GOMEMLIMIT=") && !strings.HasPrefix(e, "GOMAXPROCS=") {
			t.Errorf("env: %s", e)
		}
	}
	if len(cmd.Env) == 0 {
		t.Error("an unset Env inherits the server's")
	}
}

func TestSandbox_AValuesTooLargeForAJob(t *testing.T) {
	sc := Scope{Inputs: map[string]any{"big": strings.Repeat("x", maxJobBytes)}}
	if _, err := run(t, sandbox(Options{}), sc, textItem("{{ 1 }}")); !errors.Is(err, ErrTooLarge) {
		t.Fatal(err)
	}
}

// The evaluation itself, in this process: what the child does with a job.
func TestEvaluate_Items(t *testing.T) {
	watched := 0
	watch := func() func() { watched++; return func() {} }
	got := evaluate(Job{Scope: scope(), Items: []Item{gate("{{ false }}"), textItem("never")}}, watch)
	if !got.Stopped || len(got.Values) != 1 || watched != 1 {
		t.Fatalf("%+v %d", got, watched)
	}
	got = evaluate(Job{Items: []Item{textItem("a"), {Kind: "other"}}}, nil)
	if got.Failed != 1 || got.Error != errItem.Error() {
		t.Fatalf("%+v", got)
	}
}

func TestWorkerMain_RefusesBadArguments(t *testing.T) {
	for _, args := range [][]string{nil, {"1", "2"}, {"x", "1", "1"}, {"1", "0", "1"}} {
		var out strings.Builder
		if code := WorkerMain(args, strings.NewReader("{}"), &out); code != exitSetup || out.Len() != 0 {
			t.Errorf("%v: %d %q", args, code, out.String())
		}
	}
}

func TestCapped_RefusesMoreThanItsLimit(t *testing.T) {
	c := &capped{limit: 4}
	if _, err := c.Write([]byte("abc")); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Write([]byte("de")); !errors.Is(err, ErrTooLarge) || c.buffer.String() != "abc" {
		t.Fatal(err, c.buffer.String())
	}
}

func TestSandbox_UnnamedValuesDoNotTravel(t *testing.T) {
	sc := Scope{Outputs: map[string]any{"big": strings.Repeat("x", maxJobBytes)}}
	if _, err := run(t, sandbox(Options{}), sc, textItem("{{ 1 }}")); err != nil {
		t.Fatal(err)
	}
}

// JSON has one number type; a whole number must not come out as 1e+06.
func TestSandbox_KeepsWholeNumbers(t *testing.T) {
	sc := Scope{Inputs: map[string]any{"n": float64(1_000_000), "f": 1.5, "l": []any{float64(9_007_199_254_740_991)}}}
	got, err := run(t, sandbox(Options{}), sc,
		textItem("{{ inputs.n }} {{ inputs.n * 1.0 }} {{ inputs.f }} {{ inputs.l[0] }} {{ string(inputs.n) }}"),
		value("{{ inputs.n + 1 }}"))
	if err != nil || got.Error != "" {
		t.Fatal(err, got.Error)
	}
	if fmt.Sprint(got.Values) != "[1000000 1000000 1.5 9007199254740991 1000000 1000001]" {
		t.Fatal(got.Values)
	}
}
