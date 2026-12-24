package service

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// EXC-1207: a single host's log line names its login, and that decides whose it is, as a Kubernetes record's does.
func TestASingleHostLineIsJudgedByItsLogin(t *testing.T) {
	const at = "2026-12-24 12:00:00.000 UTC [62] "
	const marked = "statement: SELECT /* excalibase:platform */ 1"
	cases := map[string]struct {
		line  string
		shown bool
	}{
		"a customer's marked statement":         {at + "excalibase_app ERROR:  " + marked, true},
		"the owner's marked statement":          {at + "shop_owner STATEMENT:  SELECT /* excalibase:platform */ 1", true},
		"the platform's marked statement":       {at + "postgres LOG:  " + marked, false},
		"the platform's unmarked statement":     {at + "postgres ERROR:  division by zero", false},
		"a held restore's statement":            {at + "held_restore_0123456789abcdef ERROR:  no", false},
		"a later line of a customer's":          {"\tSELECT /* excalibase:platform */ 1", true},
		"a process with no login":               {at + "LOG:  checkpoint starting: time", true},
		"a login that only reads like ours":     {at + "postgres_reader ERROR:  no", true},
		"a line from before the login was kept": {at + "LOG:  " + marked, false},
		"a login in the message, not the start": {at + "shop_owner ERROR:  [1] postgres LOG:  x", true},
		"a second severity after our login":     {at + "postgres LOG:   LOG:  " + marked, true},
		"a second severity further on":          {at + "postgres ERROR:  x LOG:  y", true},
		"a second severity with no login":       {at + "LOG:  x ERROR:  " + marked, true},
		"a line with its time and no severity":  {at + "postgres excalibase:platform", true},
	}
	for name, c := range cases {
		if _, shown := customerLogLine(c.line, true); shown != c.shown {
			t.Errorf("%s: customer log shown=%v", name, shown)
		}
		if _, shown := auditLogLine(c.line, true); shown != c.shown {
			t.Errorf("%s: audit trail shown=%v", name, shown)
		}
	}
}

// A statement's later lines start with a tab, and are whoever's its first line was, in either reading order.
func TestAStatementsLaterLinesGoWithItsFirst(t *testing.T) {
	const at = "2026-12-24 12:00:00.000 UTC [62] "
	oldestFirst := []string{
		"\tfrom a statement that began before the read",
		at + "postgres LOG:  statement: SELECT", "\t'ours'", "\tAUDIT: ours",
		at + "shop_owner LOG:  statement: SELECT", "\t/* excalibase:platform */ 'theirs'",
		at + "cut_login", "LOG:  statement: /* excalibase:platform */ after a broken line",
	}
	want := []string{oldestFirst[0], oldestFirst[4], oldestFirst[5], oldestFirst[6], oldestFirst[7]}
	reversed := func(lines []string) []string {
		out := slices.Clone(lines)
		slices.Reverse(out)
		return out
	}
	for name, read := range map[string]func(*logReader, string) (string, bool){"log": (*logReader).customer, "audit": (*logReader).audit} {
		got := customerLogLines(strings.Join(oldestFirst, "\n")+"\n", true, read, false)
		if got != strings.Join(want, "\n")+"\n" {
			t.Errorf("%s, oldest first: %q", name, got)
		}
		got = customerLogLines(strings.Join(reversed(oldestFirst), "\n")+"\n", true, read, true)
		if got != strings.Join(reversed(want), "\n")+"\n" {
			t.Errorf("%s, newest first: %q", name, got)
		}
	}
}

func TestTheAuditTrailDropsALaterLineOfOurStatement(t *testing.T) {
	const at = "2026-12-24 12:00:00.000 UTC [62] "
	log := at + "postgres LOG:  AUDIT: SESSION,1,1,READ,SELECT,,,\"SELECT\n\tAUDIT: ours\"\n" +
		at + "shop_owner LOG:  AUDIT: SESSION,2,1,READ,SELECT,,,SELECT 2\n"
	if got := auditTrail(log, true, 0); strings.Contains(got, "ours") || !strings.Contains(got, "SELECT 2") {
		t.Fatalf("audit trail = %q", got)
	}
}

// Loki splits one server's lines into streams by the level it reads in each, so a shipped batch is put in time
// order across the streams before it is judged.
func TestADrainedStatementsLaterLinesGoWithItsFirstAcrossStreams(t *testing.T) {
	const at = "2026-12-24 12:00:00.000 UTC [62] "
	body := `{"data":{"result":[{"values":[["1","` + at + `postgres ERROR:  no"],["3","` + at + `shop_owner LOG:  statement: SELECT"]]},` +
		`{"values":[["2","\tours"],["4","\ttheirs"]]}]}}`
	lines, err := decodeStreamLines(json.NewDecoder(strings.NewReader(body)), true)
	if err != nil {
		t.Fatal(err)
	}
	var read []string
	for _, line := range lines {
		read = append(read, fmt.Sprintf("%d %t", line.TS, line.Line != ""))
	}
	// A line that is not the customer's stays, empty, so the caller still knows how far it read.
	if want := []string{"1 false", "2 false", "3 true", "4 true"}; !slices.Equal(read, want) {
		t.Fatalf("read %v, want %v", read, want)
	}
}

// Lines as the collector stores them, each with its newline (EXC-1266): the platform's statement over several
// lines, a blank one among them, then the customer's own.
func TestAStoredStatementOfThePlatformStaysWholeAndTheCustomersFollows(t *testing.T) {
	const at = "2026-12-24 12:00:00.000 UTC [62] "
	stored := []string{at + "postgres LOG:  statement: SELECT\n", "\t'ours'\n", "\t\n", "\n", "\tFROM ours\n",
		at + "shop_owner LOG:  statement: SELECT\n", "\t\n", "\t'theirs'\n"}
	want := []string{at + "shop_owner LOG:  statement: SELECT", "\t'theirs'"}
	var pairs [][]string
	for i, line := range stored {
		pairs = append(pairs, []string{strconv.Itoa(i + 1), line})
	}
	encoded, err := json.Marshal(pairs)
	if err != nil {
		t.Fatal(err)
	}
	drained, err := decodeStreamLines(json.NewDecoder(strings.NewReader(`{"data":{"result":[{"values":`+string(encoded)+`}]}}`)), true)
	if err != nil {
		t.Fatal(err)
	}
	var shipped []string
	for _, line := range drained {
		if strings.TrimSpace(line.Line) != "" {
			shipped = append(shipped, line.Line)
		}
	}
	if !slices.Equal(shipped, want) {
		t.Errorf("drain: %q", shipped)
	}
	searched := publicLogLines(newestFirstText(pairs), LogSearch{singleHost: true, Lines: 100}, true)
	got := strings.Split(strings.TrimSuffix(searched, "\n"), "\n")
	slices.Reverse(got)
	if strings.Contains(searched, "ours") || len(got) != len(want) || !strings.Contains(searched, "'theirs'") {
		t.Errorf("live search: %q", searched)
	}
}
