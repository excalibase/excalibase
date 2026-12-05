package apidiff

import (
	"strings"
	"testing"
	"time"
)

// A hostile script is judged by how its cost grows, never by a clock: on any runner, busy or not, a script four
// times as long must cost about four times as much. A linear pass measures near 4x; a quadratic one near 16x.
const (
	// growthSlack is the most a 4x longer script may cost relative to the shorter one: far from 4, far from 16.
	growthSlack = 10.0
	growthSteps = 4
	// noiseFloor stops a timer-resolution reading of the shorter script from inflating the ratio.
	noiseFloor = 2 * time.Millisecond
	// samples are taken of each size and the fastest kept, which drops a pause a busy runner put in one run.
	samples = 3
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

// fastest is the least time of several runs of Analyze on sql.
func fastest(sql string) time.Duration {
	best := time.Duration(1<<63 - 1)
	for range samples {
		start := time.Now()
		Analyze(sql, Postgres)
		best = min(best, time.Since(start))
	}
	return best
}

func TestHostileScriptsCostGrowsLinearlyWithTheirLength(t *testing.T) {
	for name, build := range hostileScripts {
		t.Run(name, func(t *testing.T) {
			short, long := fastest(build(MaxScriptBytes/growthSteps)), fastest(build(MaxScriptBytes))
			if limit := time.Duration(growthSlack * float64(max(short, noiseFloor))); long > limit {
				t.Fatalf("%dx the input cost %v against %v for the shorter script: over %vx, so not linear", growthSteps, long, short, growthSlack)
			}
		})
	}
}

func TestHostileScriptsHaveBoundedAnswers(t *testing.T) {
	for name, build := range hostileScripts {
		t.Run(name, func(t *testing.T) {
			got := Analyze(build(MaxScriptBytes), Postgres)
			if len(got.Ops) > maxOps || len(got.Unchecked) > maxUnchecked+1 {
				t.Fatalf("unbounded answer: %d ops, %d unchecked", len(got.Ops), len(got.Unchecked))
			}
		})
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
