package service

import (
	"bytes"
	"encoding/binary"
	"io"
	"runtime"
	"strings"
	"testing"
)

type tocFixture struct {
	desc, tag, namespace, owner, defn, drop string
}

// archiveBytes writes a pg_dump custom-format archive of the given minor
// version, as pg_dump writes one into a pipe.
func archiveBytes(minor, offsetState byte, entries []tocFixture) []byte {
	var b bytes.Buffer
	num := func(v int) {
		sign := byte(0)
		if v < 0 {
			sign, v = 1, -v
		}
		b.WriteByte(sign)
		_ = binary.Write(&b, binary.LittleEndian, uint32(v))
	}
	str := func(s string) {
		num(len(s))
		b.WriteString(s)
	}
	b.WriteString("PGDMP")
	b.Write([]byte{1, minor, 0, 4, 8, 1})
	if minor >= 15 {
		b.WriteByte(1)
	} else {
		num(-1)
	}
	for range 7 {
		num(1)
	}
	str("app")
	str("16.0")
	str("16.0")
	num(len(entries))
	for i, e := range entries {
		num(i + 1)
		num(0)
		for _, s := range []string{"0", "0", e.tag, e.desc} {
			str(s)
		}
		num(2)
		for _, s := range []string{e.defn, e.drop, "", e.namespace, "", ""} {
			str(s)
		}
		if minor >= 16 {
			num(0)
		}
		str(e.owner)
		str("false")
		str("1")
		num(-1)
		b.WriteByte(offsetState)
		b.Write(make([]byte, 8))
	}
	b.WriteString("data blocks follow")
	return b.Bytes()
}

func platformAndCustomerEntries() (customer, platform []tocFixture) {
	customer = []tocFixture{
		{desc: "SCHEMA", tag: "shop", owner: "excalibase_app", defn: "CREATE SCHEMA shop;\n"},
		{desc: "SCHEMA", tag: "extensions", owner: "app", defn: "CREATE SCHEMA extensions;\n"},
		{desc: "EXTENSION", tag: "pgcrypto"},
		{desc: "COMMENT", tag: "EXTENSION pgcrypto"},
		{desc: "PUBLICATION", tag: "my_pub", owner: "app"},
		{desc: "PUBLICATION TABLE", tag: "my_pub jobs", owner: "app"},
		{desc: "TABLE", tag: "books", namespace: "public", owner: "excalibase_app"},
		// Names that start like the platform's, or are its own, under another owner.
		{desc: "PUBLICATION", tag: "cdc_watcher_pub mine", owner: "app", defn: "CREATE PUBLICATION \"cdc_watcher_pub mine\";\n"},
		{desc: "PUBLICATION TABLE", tag: "cdc_watcher_pub mine jobs", owner: "app", defn: "ALTER PUBLICATION mine ADD TABLE jobs;\n"},
		{desc: "PUBLICATION TABLES IN SCHEMA", tag: "cdc_watcher_pub mine shop", owner: "excalibase_app", defn: "ALTER PUBLICATION mine ADD SCHEMA shop;\n"},
		{desc: "PUBLICATION", tag: "cdc_watcher_pub", owner: "app", defn: "CREATE PUBLICATION cdc_watcher_pub;\n"},
		{desc: "EVENT TRIGGER", tag: "excalibase_mine", owner: "app", defn: "CREATE EVENT TRIGGER excalibase_mine;\n"},
		// The publication is told by the whole statement, whoever owns it.
		{desc: "PUBLICATION TABLE", tag: "cdc_watcher_pub mine t", owner: "postgres", defn: "ALTER PUBLICATION \"cdc_watcher_pub mine\" ADD TABLE ONLY public.t;\n"},
	}
	platform = []tocFixture{
		{desc: "EXTENSION", tag: "pg_stat_statements", defn: "CREATE EXTENSION pg_stat_statements;\n", drop: "DROP EXTENSION pg_stat_statements;\n"},
		{desc: "COMMENT", tag: "EXTENSION pg_stat_statements", defn: "COMMENT ON EXTENSION pg_stat_statements IS 'x';\n"},
		{desc: "EXTENSION", tag: "pgaudit", defn: "CREATE EXTENSION pgaudit;\n"},
		{desc: "COMMENT", tag: "EXTENSION vector", defn: "COMMENT ON EXTENSION vector IS 'x';\n"},
		{desc: "COMMENT", tag: "EXTENSION postgis", defn: "COMMENT ON EXTENSION postgis IS 'x';\n"},
		{desc: "PUBLICATION", tag: "cdc_watcher_pub", owner: "postgres", defn: "CREATE PUBLICATION cdc_watcher_pub;\n", drop: "DROP PUBLICATION cdc_watcher_pub;\n"},
		{desc: "PUBLICATION TABLE", tag: "cdc_watcher_pub books", namespace: "public", owner: "postgres", defn: "ALTER PUBLICATION cdc_watcher_pub ADD TABLE ONLY public.books;\n"},
		{desc: "PUBLICATION TABLES IN SCHEMA", tag: "cdc_watcher_pub shop", owner: "postgres", defn: "ALTER PUBLICATION cdc_watcher_pub ADD TABLES IN SCHEMA shop;\n"},
		{desc: "EVENT TRIGGER", tag: "excalibase_guard_reserved_schemas", owner: "postgres", defn: "CREATE EVENT TRIGGER g;\n", drop: "DROP EVENT TRIGGER g;\n"},
	}
	return customer, platform
}

// emptied is what is left of the platform's entries: the entry, so that the
// count stands, with nothing to run and no owner to set.
func emptied(entries []tocFixture) []tocFixture {
	var out []tocFixture
	for _, e := range entries {
		out = append(out, tocFixture{desc: e.desc, tag: e.tag, namespace: e.namespace})
	}
	return out
}

func filtered(t *testing.T, archive []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := copyWithoutPlatformEntries(&out, bytes.NewReader(archive), "cdc_watcher_pub"); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// EXC-1334: only what the platform made is emptied, and the rest is byte for
// byte what pg_dump wrote.
func TestSnapshotArchive_EmptiesOnlyThePlatformsEntries(t *testing.T) {
	customer, platform := platformAndCustomerEntries()
	for _, minor := range []byte{14, 15, 16} {
		got := filtered(t, archiveBytes(minor, 1, append(append([]tocFixture{}, platform...), customer...)))
		want := archiveBytes(minor, 1, append(emptied(platform), customer...))
		if !bytes.Equal(got, want) {
			t.Errorf("1.%d:\ngot  %q\nwant %q", minor, got, want)
		}
	}
}

// What a customer can make large is copied through, not collected.
func TestSnapshotArchive_MemoryDoesNotGrowWithADefinition(t *testing.T) {
	const size = 32 << 20
	big := strings.Repeat("x", size)
	for name, entry := range map[string]tocFixture{
		"a function":                    {desc: "FUNCTION", tag: "big()", owner: "app", defn: big},
		"a publication named like ours": {desc: "PUBLICATION TABLE", tag: "cdc_watcher_pub mine t", owner: "app", defn: big},
		"a drop statement":              {desc: "VIEW", tag: "v", owner: "app", defn: "x", drop: big},
	} {
		in := archiveBytes(16, 1, []tocFixture{entry})
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		err := copyWithoutPlatformEntries(io.Discard, bytes.NewReader(in), "cdc_watcher_pub")
		runtime.ReadMemStats(&after)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if used := after.TotalAlloc - before.TotalAlloc; used > 1<<20 {
			t.Errorf("%s of %d MB: the filter allocated %d KB", name, size>>20, used>>10)
		}
		if got := filtered(t, in); !bytes.Equal(got, in) {
			t.Errorf("%s came out changed", name)
		}
	}
}

// A dump that dies after some of the file has gone out ends as an error.
func TestSnapshotArchive_DiesHalfway(t *testing.T) {
	entries := []tocFixture{{desc: "FUNCTION", tag: "a()", defn: strings.Repeat("a", 1<<20)}, {desc: "FUNCTION", tag: "b()", defn: strings.Repeat("b", 1<<20)}}
	whole := archiveBytes(16, 1, entries)
	for _, at := range []int{200, len(whole) / 4, len(whole) / 2, len(whole) - 100} {
		if err := copyWithoutPlatformEntries(io.Discard, bytes.NewReader(whole[:at]), "cdc_watcher_pub"); err == nil {
			t.Errorf("cut at %d of %d: no error", at, len(whole))
		}
	}
}

// The schema the platform installs extensions into exists in a new project
// once one is turned on there, so creating it again must not be an error.
func TestSnapshotArchive_PlatformExtensionSchemaMayExist(t *testing.T) {
	got := filtered(t, archiveBytes(16, 1, []tocFixture{{desc: "SCHEMA", tag: "extensions", owner: "postgres", defn: "CREATE SCHEMA extensions;\n"}}))
	// The comment first is what stops pg_restore --no-owner writing its own.
	if !strings.Contains(string(got), "-- the platform's schema for extensions\nCREATE SCHEMA IF NOT EXISTS extensions;\n") {
		t.Fatalf("got %q", got)
	}
}

func TestSnapshotArchive_RefusesWhatItCannotRewrite(t *testing.T) {
	customer, _ := platformAndCustomerEntries()
	whole := archiveBytes(16, 1, customer)
	for name, archive := range map[string][]byte{
		"a newer format":          archiveBytes(17, 1, customer),
		"recorded data positions": archiveBytes(16, 2, customer),
		"a cut table of contents": whole[:len(whole)/2],
		"a cut header":            whole[:9],
	} {
		var out bytes.Buffer
		if err := copyWithoutPlatformEntries(&out, bytes.NewReader(archive), "cdc_watcher_pub"); err == nil || out.Len() != 0 {
			t.Errorf("%s: err %v, %d bytes written; want an error and nothing written", name, err, out.Len())
		}
	}
}

// What is not a custom-format archive passes as it came.
func TestSnapshotArchive_PassesOtherBytesThrough(t *testing.T) {
	for _, in := range []string{"", "PG", "-- plain SQL dump\n", "PGDMP-binary-dump"} {
		if got := filtered(t, []byte(in)); string(got) != in {
			t.Errorf("%q came out as %q", in, got)
		}
	}
}
