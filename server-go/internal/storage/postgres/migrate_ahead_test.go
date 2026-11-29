package postgres

import "testing"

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
