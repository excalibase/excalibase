package postgres

import (
	"errors"
	"strings"
	"testing"

	"github.com/golang-migrate/migrate/v4"
)

// EXC-906: with migrations run by a Job before the pods start, a pod only
// checks that the schema it finds is one it can run on.
func TestSchemaVerdict(t *testing.T) {
	cases := []struct {
		name    string
		current uint
		dirty   bool
		latest  uint
		floor   uint
		want    string // substring of the error, "" for none
	}{
		{"schema equal", 120, false, 120, 0, ""},
		{"schema newer above the floor", 125, false, 120, 120, ""},
		{"schema newer below the floor", 125, false, 120, 124, "124"},
		{"schema behind", 118, false, 120, 0, "migrate"},
		{"no schema at all", 0, false, 120, 0, "migrate"},
		{"dirty", 120, true, 120, 0, "dirty"},
		{"dirty and newer", 125, true, 120, 0, "dirty"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := schemaVerdict(c.current, c.dirty, c.latest, c.floor)
			if c.want == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("want an error containing %q, got %v", c.want, err)
			}
		})
	}
}

func TestSchemaVerdictNamesBothNumbersBelowTheFloor(t *testing.T) {
	err := schemaVerdict(125, false, 120, 124)
	if err == nil || !strings.Contains(err.Error(), "120") || !strings.Contains(err.Error(), "124") {
		t.Fatalf("message must name this release's 120 and the floor 124, got %v", err)
	}
}

// EXC-906: `provisioning migrate` runs the same step the boot does.
func TestMigrateRunsEverythingPending(t *testing.T) {
	runner := &fakeRunner{versions: []uint{118}}
	if err := applyMigrations(runner, 120, floorOf(0)); err != nil || runner.upCalls != 1 {
		t.Fatalf("pending migrations must run once: err=%v calls=%d", err, runner.upCalls)
	}
}

func TestSchemaStateReadsAMissingVersionTableAsZero(t *testing.T) {
	version, dirty, err := schemaState(func() (uint, bool, error) { return 0, false, migrate.ErrNilVersion })
	if err != nil || version != 0 || dirty {
		t.Fatalf("got %d %v %v", version, dirty, err)
	}
	if _, _, err := schemaState(func() (uint, bool, error) { return 0, false, errors.New("boom") }); err == nil {
		t.Fatal("a read failure must surface")
	}
}
