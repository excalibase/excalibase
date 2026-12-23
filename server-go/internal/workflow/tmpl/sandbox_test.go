package tmpl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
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

	start := time.Now()
	_, err = run(t, sandbox(Options{EvalTimeout: 200 * time.Millisecond}), big, value(slowExpression))
	if !errors.Is(err, ErrTooSlow) || time.Since(start) > 3*time.Second {
		t.Errorf("loop: %v after %v", err, time.Since(start))
	}
}

// slowExpression compares two 255 KiB strings once per character.
const slowExpression = "{{ len(filter(split(inputs.s,''), inputs.s == inputs.u && inputs.u == inputs.s && inputs.s == inputs.u && inputs.u == inputs.s)) }}"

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
	if err := s.turns.acquire(context.Background(), "other"); err != nil { // another task holds the only slot
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := s.Run(ctx, Job{}); !errors.Is(err, ErrSandboxUnavailable) {
		t.Fatal(err)
	}
	s.turns.release("other")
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
	cmd := sandbox(Options{}).command(context.Background(), time.Second)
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

// A task's own time starts when its child does, not while it waits for a turn.
func TestSandbox_TheTasksTimeoutStartsAtItsTurn(t *testing.T) {
	s := sandbox(Options{EvalTimeout: 5 * time.Second})
	if err := s.turns.acquire(context.Background(), "other"); err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(300*time.Millisecond, func() { s.turns.release("other") })
	got, err := s.Run(context.Background(), Job{Timeout: 200 * time.Millisecond, Items: []Item{textItem("{{ 1 }}")}})
	if err != nil || got.Error != "" {
		t.Fatal(err, got.Error)
	}
	big := Scope{Inputs: map[string]any{"s": strings.Repeat("a", 255<<10), "u": strings.Repeat("a", 255<<10)}}
	slow := Job{Scope: big, Timeout: 100 * time.Millisecond, Items: []Item{value(slowExpression)}}
	start := time.Now()
	if _, err := s.Run(context.Background(), slow); !errors.Is(err, ErrTimedOut) || time.Since(start) > 900*time.Millisecond {
		t.Fatalf("%v after %v", err, time.Since(start))
	}
}

// fakeWorker is a shell script standing in for the child.
func fakeWorker(t *testing.T, script string) *Sandbox {
	t.Helper()
	path := filepath.Join(t.TempDir(), "worker")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return sandbox(Options{Path: path})
}

// Only a child that could not start or set its limits is the platform's fault:
// anything else would be tried for ever.
func TestSandbox_WhoseFaultADeadChildIs(t *testing.T) {
	for script, want := range map[string]error{
		"exit 3": ErrTooSlow, "exit 4": ErrSandboxUnavailable, "exit 5": ErrBadJob, "exit 2": ErrTooCostly,
		"kill -9 $$": ErrTooCostly, "echo nonsense": ErrBadJob, "head -c 9000000 /dev/zero": ErrTooLarge,
	} {
		if _, err := run(t, fakeWorker(t, script), Scope{}, textItem("x")); !errors.Is(err, want) {
			t.Errorf("%s: %v", script, err)
		}
	}
}

func TestSandbox_DoesNotWaitForWhatTheChildLeftBehind(t *testing.T) {
	start := time.Now()
	_, err := run(t, fakeWorker(t, "sleep 4 & exit 0"), Scope{}, textItem("x"))
	if !errors.Is(err, ErrBadJob) || time.Since(start) > 3*time.Second {
		t.Fatalf("%v after %v", err, time.Since(start))
	}
}

// Results that cannot be written as JSON fail their expression, by name.
func TestSandbox_ValuesThatCannotBeStored(t *testing.T) {
	for _, src := range []string{
		"{{ 1/0 }}", "{{ -1/0 }}", "{{ float('NaN') }}", "{{ [float('Inf')] }}",
		"{{ date('9999-12-31') + duration('48h') }}", "{{ {'a': float('NaN')} }}",
	} {
		got, err := run(t, sandbox(Options{}), Scope{}, value(src))
		if err != nil || !strings.HasPrefix(got.Error, "expression 1: ") {
			t.Errorf("%s: %v %+v", src, err, got)
		}
	}
}

func TestSandbox_AJobTheChildCannotReadFailsTheTask(t *testing.T) {
	var deep any = 1
	for range 10001 {
		deep = []any{deep}
	}
	_, err := run(t, sandbox(Options{}), Scope{Inputs: map[string]any{"d": deep}}, textItem("{{ inputs.d }}"))
	if !errors.Is(err, ErrBadJob) {
		t.Fatal(err)
	}
}

func TestSandbox_Defaults(t *testing.T) {
	want := Options{Path: "/bin/excalibase-wfeval", EvalTimeout: time.Second, TaskTimeout: 5 * time.Second,
		MemoryBytes: 64 << 20, Concurrency: 1, MaxWait: 10 * time.Second}
	if got := NewSandbox(Options{}).options; got != want {
		t.Fatalf("%+v", got)
	}
}

func TestSandbox_Ready(t *testing.T) {
	if err := sandbox(Options{}).Ready(); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(t.TempDir(), "not-executable")
	if err := os.WriteFile(plain, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/nonexistent/wfeval", plain, t.TempDir()} {
		if err := sandbox(Options{Path: path}).Ready(); err == nil {
			t.Errorf("%s accepted", path)
		}
	}
}

// The slot is taken for as long as the child runs, and the wait for it ends.
func TestSandbox_HoldsItsSlotAndBoundsTheWait(t *testing.T) {
	s := fakeWorker(t, "exec sleep 1")
	s.options.MaxWait = 100 * time.Millisecond
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = s.Run(context.Background(), Job{Project: "a"})
	}()
	time.Sleep(300 * time.Millisecond)
	start := time.Now()
	_, err := s.Run(context.Background(), Job{Project: "b"})
	if !errors.Is(err, ErrSandboxUnavailable) || time.Since(start) > 500*time.Millisecond {
		t.Errorf("%v after %v", err, time.Since(start))
	}
	<-done
}

func TestSandbox_TemplatesTooLargeAreNotParsed(t *testing.T) {
	items := []any{strings.Repeat("x", maxJobBytes/2), strings.Repeat("x", maxJobBytes/2+1)}
	// The value that cannot be encoded shows the job was refused before encoding.
	sc := Scope{Inputs: map[string]any{"n": math.NaN()}}
	if _, err := run(t, sandbox(Options{}), sc, value(items)); !errors.Is(err, ErrTooLarge) {
		t.Fatal(err)
	}
	if n := sourceBytes(items); n <= maxJobBytes {
		t.Fatal(n)
	}
}

// startWorker runs the real child with its input held open.
func startWorker(t *testing.T, perJobMillis string) (*exec.Cmd, io.Closer) {
	t.Helper()
	cmd := exec.Command(workerPath, strconv.Itoa(64<<20), "1000", perJobMillis)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	return cmd, in
}

func TestWorker_EndsItselfWhenTheServerDoesNot(t *testing.T) {
	cmd, in := startWorker(t, "100")
	defer in.Close()
	killer := time.AfterFunc(5*time.Second, func() { _ = cmd.Process.Kill() })
	defer killer.Stop()
	_ = cmd.Wait()
	if code := cmd.ProcessState.ExitCode(); code != exitTooSlow {
		t.Fatal(code)
	}
}

func TestWorker_IsFirstForTheKernelToTake(t *testing.T) {
	cmd, in := startWorker(t, "4000")
	defer func() {
		_ = in.Close()
		_ = cmd.Wait()
	}()
	path := fmt.Sprintf("/proc/%d/oom_score_adj", cmd.Process.Pid)
	var got []byte
	for range 200 {
		if got, _ = os.ReadFile(path); strings.TrimSpace(string(got)) == "1000" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("oom_score_adj %q", got)
}

func TestWorker_ReadsOnlySoMuch(t *testing.T) {
	big := `{"items":[{"kind":"text","source":"` + strings.Repeat("x", maxJobBytes) + `"}]}`
	if _, err := readJob(strings.NewReader(big)); err == nil {
		t.Fatal("read past the limit")
	}
}
