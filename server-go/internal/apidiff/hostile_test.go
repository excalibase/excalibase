//go:build unix

package apidiff

import (
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A hostile script is judged by how its cost grows, never by a clock: on any runner, busy or not, a script four
// times as long must cost about four times as much. A linear pass measures 4x to 6x (cache effects, and up to 8x on a
// loaded runner for the worst script); a quadratic one near 16x.
// Cost is the CPU time the process spends, not the wall time, so a runner that is busy with other work does not
// move it; a hang or a slow-but-linear script is caught by an absolute ceiling per call instead.
const (
	// growthSlack is the most a 4x longer script may cost relative to the shorter one: above what a linear script
	// reaches, below a quadratic one. A script fails only when two measurements in a row are over it.
	growthSlack = 8.0
	growthSteps = 4
	// samples are taken of each size and the cheapest kept, which drops a pause a busy runner put in one sample.
	samples = 5
	// sampleCPU is how much CPU time one sample spends at least: a fast script is repeated until it does, and
	// the sample's cost is divided by the repeats, so a timer's resolution never decides a ratio.
	sampleCPU = 30 * time.Millisecond
	// callCeiling is the most one analysis of the largest script may take, however the machine is loaded.
	callCeiling = 30 * time.Second
)

func repeatTo(size int, prefix, unit string) string {
	return prefix + strings.Repeat(unit, (size-len(prefix))/len(unit))
}

// hostileScripts are the scripts that once cost more than their length, built at any size.
var hostileScripts = map[string]func(size int) string{
	"many dollar quotes":     func(size int) string { return repeatTo(size, "SELECT ", "$a$x$a$ ") },
	"unclosed dollar quotes": func(size int) string { return repeatTo(size, "SELECT ", "$a$x") },
	"long dollar tag": func(size int) string {
		return "SELECT $" + strings.Repeat("a", size/2-10) + "$" + strings.Repeat("a", size/2-10)
	},
	"unreadable actions":     func(size int) string { return repeatTo(size, "ALTER TABLE t ", "x,") },
	"many dropped columns":   func(size int) string { return repeatTo(size, "ALTER TABLE t ", "DROP COLUMN c,") },
	"many statements":        func(size int) string { return repeatTo(size, "", "DROP TABLE t;") },
	"many unread statements": func(size int) string { return repeatTo(size, "", "DROP TYPE t;") },
}

// processCPU is the CPU time the whole process has used, user and system.
func processCPU() time.Duration {
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		panic(err)
	}
	return time.Duration(usage.Utime.Nano() + usage.Stime.Nano())
}

// cpuPerCall is the least CPU time one Analyze of sql costs over several samples. Each sample starts from a
// collected heap and repeats the call until it has used sampleCPU, so a cheap call is still measured in
// milliseconds.
func cpuPerCall(sql string) time.Duration {
	best := time.Duration(1<<63 - 1)
	repeats := 1
	for range samples {
		runtime.GC()
		start := processCPU()
		for range repeats {
			Analyze(sql, Postgres)
		}
		spent := processCPU() - start
		best = min(best, spent/time.Duration(repeats))
		if spent < sampleCPU {
			repeats = max(repeats+1, int(float64(repeats)*float64(sampleCPU)/float64(max(spent, time.Microsecond))))
		}
	}
	return best
}

// within runs Analyze of sql; false means it has not answered inside the ceiling, and its goroutine is left
// running.
func within(sql string) (Analysis, bool) {
	answered := make(chan Analysis, 1)
	go func() { answered <- Analyze(sql, Postgres) }()
	select {
	case got := <-answered:
		return got, true
	case <-time.After(callCeiling):
		return Analysis{}, false
	}
}

// growth is how many times dearer the longest script is than one a quarter its length.
func growth(build func(int) string, long string) float64 {
	short := cpuPerCall(build(MaxScriptBytes / growthSteps))
	return float64(cpuPerCall(long)) / float64(short)
}

// checkHostile runs one script through the ceiling, the answer caps and the growth check, and sets hung when
// the script never answered.
func checkHostile(t *testing.T, name string, build func(int) string, hung *bool) {
	long := build(MaxScriptBytes)
	got, answered := within(long)
	if !answered {
		*hung = true
		t.Fatalf("%s: one analysis of %d bytes has not finished in %v", name, len(long), callCeiling)
	}
	if len(got.Ops) > maxOps || len(got.Unchecked) > maxUnchecked+1 {
		t.Fatalf("unbounded answer: %d ops, %d unchecked", len(got.Ops), len(got.Unchecked))
	}
	// The smaller of two measurements: a pause that inflates one does not inflate both.
	ratio := growth(build, long)
	if ratio > growthSlack {
		ratio = min(ratio, growth(build, long))
	}
	if ratio > growthSlack {
		t.Fatalf("%dx the input costs %.1fx the CPU: over %vx, so not linear", growthSteps, ratio, growthSlack)
	}
}

func TestHostileScripts(t *testing.T) {
	hung := false
	for name, build := range hostileScripts {
		t.Run(name, func(t *testing.T) { checkHostile(t, name, build, &hung) })
		if hung {
			t.FailNow() // the abandoned goroutine would pollute every later CPU sample
		}
	}
}

func TestOneUnreadStatementIsReportedOnce(t *testing.T) {
	got := Analyze(`ALTER TABLE t x, y, z`, Postgres)
	if len(got.Unchecked) != 1 {
		t.Fatalf("got %v", got.Unchecked)
	}
}

func TestTooManyChangesAreSaidToBeUnchecked(t *testing.T) {
	got := Analyze(strings.Repeat("DROP TABLE t;", maxOps+1), Postgres)
	if len(got.Ops) != maxOps || len(got.Unchecked) != 1 || got.Unchecked[0].Statement != maxOps+1 {
		t.Fatalf("%d ops, unchecked %v", len(got.Ops), got.Unchecked)
	}
}

func TestUncheckedListIsCappedWithACount(t *testing.T) {
	got := Analyze(strings.Repeat("DROP TYPE t;", maxUnchecked+5), Postgres)
	if len(got.Unchecked) != maxUnchecked+1 || !strings.Contains(got.Unchecked[maxUnchecked].SQL, "5 more") {
		t.Fatalf("got %d: %v", len(got.Unchecked), got.Unchecked[len(got.Unchecked)-1])
	}
}

func TestOversizedScriptIsNotRead(t *testing.T) {
	got := Analyze("DROP TABLE t;"+strings.Repeat(" ", MaxScriptBytes), Postgres)
	if len(got.Ops) != 0 || len(got.Unchecked) != 1 {
		t.Fatalf("got %v %v", got.Ops, got.Unchecked)
	}
}

func TestDollarQuoteAfterMultibyteTextStillCloses(t *testing.T) {
	got := Analyze(`SELECT 'é', $q$ ü DROP TABLE a; $q$; DROP TABLE b`, Postgres)
	wantOps(t, got, DropTable{Table: "b"})
}
