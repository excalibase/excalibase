package schema

import (
	"slices"
	"testing"
)

// EXC-1083: the page lists only extensions this database can really enable,
// and what is already installed.

func offer(name string, edit func(*extensionRow)) extensionRow {
	row := extensionRow{info: ExtensionInfo{Name: name}, direct: true, requiresMet: true}
	if edit != nil {
		edit(&row)
	}
	return row
}

func offeredNames(exts []ExtensionInfo) []string {
	names := make([]string, 0, len(exts))
	for _, e := range exts {
		names = append(names, e.Name)
	}
	return names
}

func installed(row *extensionRow) {
	version := "1.0"
	row.info.InstalledVersion = &version
}

func untrusted(row *extensionRow) { row.direct = false }

func TestOfferedExtensionsListsOnlyWhatCanBeEnabled(t *testing.T) {
	rows := []extensionRow{
		offer("citext", nil),
		offer("dblink", nil),     // not allowed
		offer("documentdb", nil), // the platform's own
		offer("pg_cron", nil),    // the platform's own
		offer("pg_stat_statements", untrusted),
		offer("vector", untrusted),
		offer("postgis", untrusted),
		offer("earthdistance", func(r *extensionRow) { r.direct, r.requiresMet = true, false }),
	}
	if got, want := offeredNames(offeredExtensions(rows, false)), []string{"citext"}; !slices.Equal(got, want) {
		t.Errorf("without the platform path: %v, want %v", got, want)
	}
	if got, want := offeredNames(offeredExtensions(rows, true)), []string{"citext", "vector", "postgis"}; !slices.Equal(got, want) {
		t.Errorf("with the platform path: %v, want %v", got, want)
	}
}

func TestOfferedExtensionsKeepsInstalledOnesAndSaysWhichCanBeDisabled(t *testing.T) {
	rows := []extensionRow{
		offer("plpgsql", installed),
		offer("citext", func(r *extensionRow) { installed(r); r.droppable = true }),
		offer("vector", func(r *extensionRow) { installed(r); r.direct = false }),
		offer("pg_stat_statements", func(r *extensionRow) { installed(r); r.direct = false }),
	}
	got := map[string]bool{}
	for _, e := range offeredExtensions(rows, true) {
		got[e.Name] = e.CanDisable
	}
	want := map[string]bool{"plpgsql": false, "citext": true, "vector": true, "pg_stat_statements": false}
	if len(got) != len(want) {
		t.Fatalf("listed %v, want %v", got, want)
	}
	for name, can := range want {
		if got[name] != can {
			t.Errorf("%s: canDisable %v, want %v", name, got[name], can)
		}
	}
	if offeredExtensions(rows[2:3], false)[0].CanDisable {
		t.Error("vector without the platform path: canDisable true, want false")
	}
}

func TestPlatformExtensionStatementsAreFixedText(t *testing.T) {
	cases := map[string]string{
		"vector":  "CREATE EXTENSION IF NOT EXISTS vector SCHEMA public;",
		"postgis": "CREATE EXTENSION IF NOT EXISTS postgis SCHEMA public;",
	}
	for name, want := range cases {
		if got, ok := PlatformCreateSQL(name); !ok || got != want {
			t.Errorf("PlatformCreateSQL(%q) = %q, %v", name, got, ok)
		}
	}
	if got, _ := PlatformDropSQL("vector", false); got != "DROP EXTENSION IF EXISTS vector;" {
		t.Errorf("drop = %q", got)
	}
	if got, _ := PlatformDropSQL("postgis", true); got != "DROP EXTENSION IF EXISTS postgis CASCADE;" {
		t.Errorf("drop cascade = %q", got)
	}
	// Exact names only: nothing is trimmed, lower-cased or quoted into a statement.
	for _, name := range []string{"", "dblink", "citext", "earthdistance", "Vector", " vector", "vector; DROP ROLE x"} {
		if sql, ok := PlatformCreateSQL(name); ok {
			t.Errorf("PlatformCreateSQL(%q) = %q, want refused", name, sql)
		}
		if sql, ok := PlatformDropSQL(name, true); ok {
			t.Errorf("PlatformDropSQL(%q) = %q, want refused", name, sql)
		}
		if IsPlatformExtension(name) {
			t.Errorf("IsPlatformExtension(%q) = true", name)
		}
	}
}
