package apidiff

import (
	"strings"
	"testing"
	"time"
)

// hostileBudget is far above what a linear pass over 1 MiB takes (under a
// second of CPU, measured at 0.7s with the race detector), with room for a
// CI runner that is busy with other jobs, and far below the minutes a
// quadratic one takes.
const hostileBudget = 30 * time.Second

func repeatTo(size int, prefix, unit string) string {
	return prefix + strings.Repeat(unit, (size-len(prefix))/len(unit))
}

func analyzeWithin(t *testing.T, sql string, d Dialect) Analysis {
	t.Helper()
	done := make(chan Analysis, 1)
	go func() { done <- Analyze(sql, d) }()
	select {
	case got := <-done:
		return got
	case <-time.After(hostileBudget):
		t.Fatalf("Analyze took over %v on %d bytes starting %.40q", hostileBudget, len(sql), sql)
		return Analysis{}
	}
}

func TestHostileScriptsFinishQuickly(t *testing.T) {
	size := MaxScriptBytes
	cases := map[string]string{
		"many dollar quotes":     repeatTo(size, "SELECT ", "$a$x$a$ "),
		"unclosed dollar quotes": repeatTo(size, "SELECT ", "$a$x"),
		"long dollar tag":        "SELECT $" + strings.Repeat("a", size/2-10) + "$" + strings.Repeat("a", size/2-10),
		"unreadable actions":     repeatTo(size, "ALTER TABLE t ", "x,"),
		"many dropped columns":   repeatTo(size, "ALTER TABLE t ", "DROP COLUMN c,"),
		"many statements":        repeatTo(size, "", "DROP TABLE t;"),
		"many unread statements": repeatTo(size, "", "DROP TYPE t;"),
	}
	for name, sql := range cases {
		t.Run(name, func(t *testing.T) {
			got := analyzeWithin(t, sql, Postgres)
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
