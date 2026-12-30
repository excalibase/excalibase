package service

import (
	"strings"
	"testing"
)

// EXC-1371: pg_upgrade refuses a database that does not allow connections, after writes have stopped.

func blockersFrom(t *testing.T, lines ...string) []string {
	t.Helper()
	findings, err := parsePreflight(preflightLines(append(lines, preflightDoneMarker)...))
	if err != nil {
		t.Fatal(err)
	}
	return preflightBlockers(findings, "app", "17", nil)
}

func TestPreflightNamesEveryClosedDatabaseAndHowToOpenIt(t *testing.T) {
	blockers := blockersFrom(t, "closed"+fieldSep+"archive", "closed"+fieldSep+`my "old" one`)

	want := []string{
		`database "archive" does not allow connections, so it cannot be upgraded; open it with: ALTER DATABASE "archive" ALLOW_CONNECTIONS true`,
		`database "my \"old\" one" does not allow connections, so it cannot be upgraded; open it with: ALTER DATABASE "my ""old"" one" ALLOW_CONNECTIONS true`,
	}
	if strings.Join(blockers, "\n") != strings.Join(want, "\n") {
		t.Fatalf("blockers %q", blockers)
	}
}

func TestPreflightNamesThousandsOfClosedDatabases(t *testing.T) {
	lines := make([]string, 2000)
	for i := range lines {
		lines[i] = "closed" + fieldSep + strings.Repeat("d", 63)
	}
	if blockers := blockersFrom(t, lines...); len(blockers) != len(lines) {
		t.Fatalf("%d blockers", len(blockers))
	}
}

// A name that breaks the answer into lines refuses the upgrade; it is never read as no finding.
func TestPreflightRefusesAClosedDatabaseNameItCannotRead(t *testing.T) {
	if _, err := parsePreflight(preflightLines("closed"+fieldSep+"two", "lines", preflightDoneMarker)); err == nil {
		t.Fatal("read it")
	}
}

func TestPreflightScriptLooksForClosedDatabases(t *testing.T) {
	want := "SELECT 'closed', datname FROM pg_catalog.pg_database WHERE NOT datallowconn AND datname OPERATOR(pg_catalog.<>) 'template0'"
	if !strings.Contains(preflightScript(), want) {
		t.Fatal(preflightScript())
	}
}

const helperSentence = `"app_shadow" is the helper database prisma migrate dev works in; running it again, or dropping what is in it, clears what your migrations no longer make`

func TestPreflightSaysWhatTheHelperDatabaseIs(t *testing.T) {
	for name, line := range map[string]string{
		"reg column": "reg" + fieldSep + "app_shadow" + fieldSep + "1",
		"extension":  "ext" + fieldSep + "app_shadow" + fieldSep + "dblink",
	} {
		t.Run(name, func(t *testing.T) {
			blockers := blockersFrom(t, line)
			if len(blockers) != 1 || !strings.HasSuffix(blockers[0], ". "+helperSentence) {
				t.Fatalf("blockers %q", blockers)
			}
		})
	}
}

// Another database of the customer's, whatever its name ends in, is not the helper.
func TestPreflightDoesNotCallAnotherDatabaseTheHelper(t *testing.T) {
	blockers := blockersFrom(t, "reg"+fieldSep+"app"+fieldSep+"1", "reg"+fieldSep+"old_shadow"+fieldSep+"1")
	if joined := strings.Join(blockers, "|"); len(blockers) != 2 || strings.Contains(joined, "helper") {
		t.Fatalf("blockers %q", blockers)
	}
}
