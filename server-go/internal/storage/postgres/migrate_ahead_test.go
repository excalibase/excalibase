package postgres

import (
	"errors"
	"log"
	"os"
	"strings"
	"testing"
)

// EXC-906: after an upgrade the schema is ahead of a rolled-back binary.
// golang-migrate refuses that ("no migration found for version N"); the old
// binary must start on the newer schema instead.
func TestSchemaAheadOfBinary(t *testing.T) {
	cases := []struct {
		name    string
		current uint
		dirty   bool
		latest  uint
		want    bool
	}{
		{"database newer", 121, false, 120, true},
		{"database equal", 120, false, 120, false},
		{"database behind", 119, false, 120, false},
		{"newer but dirty is still an error", 121, true, 120, false},
		{"fresh database", 0, false, 120, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := schemaAheadOfBinary(c.current, c.dirty, c.latest); got != c.want {
				t.Fatalf("schemaAheadOfBinary(%d, %v, %d) = %v, want %v", c.current, c.dirty, c.latest, got, c.want)
			}
		})
	}
}

func TestLatestKnownMigrationIsTheHighestEmbeddedVersion(t *testing.T) {
	versions := migrationVersions(t)
	want := uint(versions[len(versions)-1])
	got, err := latestKnownMigration()
	if err != nil {
		t.Fatalf("latestKnownMigration: %v", err)
	}
	if got != want {
		t.Fatalf("latestKnownMigration = %d, want %d", got, want)
	}
}

type fakeRunner struct {
	versions []uint // Version() answers, in order; the last repeats
	dirty    bool
	upErr    error
	upCalls  int
	calls    int
}

func (f *fakeRunner) Version() (uint, bool, error) {
	i := min(f.calls, len(f.versions)-1)
	f.calls++
	return f.versions[i], f.dirty, nil
}

func (f *fakeRunner) Up() error {
	f.upCalls++
	return f.upErr
}

func floorOf(floor uint) func() (uint, error) {
	return func() (uint, error) { return floor, nil }
}

func TestApplyMigrationsRunsUpWhenNotAhead(t *testing.T) {
	runner := &fakeRunner{versions: []uint{118}}
	if err := applyMigrations(runner, 120, floorOf(0)); err != nil {
		t.Fatal(err)
	}
	if runner.upCalls != 1 {
		t.Fatalf("Up called %d times, want 1", runner.upCalls)
	}
}

func TestApplyMigrationsSkipsUpWhenAheadAboveTheFloor(t *testing.T) {
	runner := &fakeRunner{versions: []uint{125}}
	if err := applyMigrations(runner, 120, floorOf(120)); err != nil {
		t.Fatalf("a newer schema above the floor must start: %v", err)
	}
	if runner.upCalls != 0 {
		t.Fatal("Up must not run on a newer schema")
	}
}

func TestApplyMigrationsRefusesWhenTheFloorIsAboveThisBinary(t *testing.T) {
	runner := &fakeRunner{versions: []uint{125}}
	err := applyMigrations(runner, 120, floorOf(124))
	if err == nil {
		t.Fatal("a binary below the compatibility floor must refuse to start")
	}
	for _, want := range []string{"120", "124"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("message %q must name %s", err, want)
		}
	}
}

func TestApplyMigrationsReadsTheFloorErrorAsFatal(t *testing.T) {
	runner := &fakeRunner{versions: []uint{125}}
	failing := func() (uint, error) { return 0, errors.New("read floor") }
	if err := applyMigrations(runner, 120, failing); err == nil {
		t.Fatal("an unreadable floor must stop the start, not be ignored")
	}
}

// A newer release can migrate between our version check and Up (a pod restarting mid rolling
// deploy): Up then fails, and the second look finds the schema ahead.
func TestApplyMigrationsRechecksWhenUpFails(t *testing.T) {
	runner := &fakeRunner{versions: []uint{119, 125}, upErr: errors.New("no migration found for version 125")}
	if err := applyMigrations(runner, 120, floorOf(0)); err != nil {
		t.Fatalf("schema moved ahead during start, must start: %v", err)
	}
}

func TestApplyMigrationsKeepsAnUpFailureWhenNotAhead(t *testing.T) {
	runner := &fakeRunner{versions: []uint{119}, upErr: errors.New("syntax error")}
	err := applyMigrations(runner, 120, floorOf(0))
	if err == nil || !strings.Contains(err.Error(), "syntax error") {
		t.Fatalf("a real migration failure must surface, got %v", err)
	}
}

func TestApplyMigrationsStillRefusesTheFloorAfterARecheck(t *testing.T) {
	runner := &fakeRunner{versions: []uint{119, 125}, upErr: errors.New("boom")}
	if err := applyMigrations(runner, 120, floorOf(124)); err == nil {
		t.Fatal("the floor applies on the recheck path too")
	}
}

func captureLog(t *testing.T) *strings.Builder {
	t.Helper()
	var out strings.Builder
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &out
}

func TestApplyMigrationsWarnsOnlyAfterTheFloorAllowsIt(t *testing.T) {
	out := captureLog(t)
	if err := applyMigrations(&fakeRunner{versions: []uint{125}}, 120, floorOf(124)); err == nil {
		t.Fatal("below the floor must refuse")
	}
	if strings.Contains(out.String(), "migrations left as they are") {
		t.Fatalf("a refused start must not say it is starting: %q", out)
	}
	if err := applyMigrations(&fakeRunner{versions: []uint{125}}, 120, floorOf(120)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "migrations left as they are") || !strings.Contains(out.String(), "125") {
		t.Fatalf("an accepted newer schema must be logged with its version: %q", out)
	}
}

func TestApplyMigrationsWarnsOnTheRecheckPathToo(t *testing.T) {
	out := captureLog(t)
	runner := &fakeRunner{versions: []uint{119, 125}, upErr: errors.New("boom")}
	if err := applyMigrations(runner, 120, floorOf(0)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "migrations left as they are") {
		t.Fatalf("recheck path must log: %q", out)
	}
}

func TestApplyMigrationsIsQuietWhenNotAhead(t *testing.T) {
	out := captureLog(t)
	if err := applyMigrations(&fakeRunner{versions: []uint{118}}, 120, floorOf(0)); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("nothing to say: %q", out)
	}
}
