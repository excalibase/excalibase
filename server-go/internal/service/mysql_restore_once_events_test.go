package service

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// EXC-1370: what is made again from a dump before a replay.

func dumpArchive(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var out bytes.Buffer
	archive := tar.NewWriter(&out)
	for name, content := range files {
		if err := archive.WriteHeader(&tar.Header{Name: "dump/" + name, Mode: 0o600, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}
		if _, err := archive.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func dumpedEvent(name, schedule string) string {
	return "-- begin event `app`.`" + name + "`\nDELIMITER ;;\n/*!50106 CREATE EVENT IF NOT EXISTS `" + name +
		"` ON SCHEDULE " + schedule + " DISABLE DO SELECT 1 */ ;;\n-- end event `app`.`" + name + "`\n\n"
}

func TestOnlyOneTimeEventsThatAreDroppedOnceRunAreMadeAgain(t *testing.T) {
	schema := "USE `app`;\n\n" + dumpedEvent("once", "AT '2026-10-11 07:00:00' ON COMPLETION NOT PRESERVE") +
		dumpedEvent("kept", "AT '2026-10-11 07:00:00' ON COMPLETION PRESERVE") +
		dumpedEvent("daily", "EVERY 1 DAY ON COMPLETION NOT PRESERVE")
	got, err := onceEventStatements(bytes.NewReader(dumpArchive(t, map[string]string{
		"app.sql": schema, "app@t.sql": dumpedEvent("table-file", "AT 'x' ON COMPLETION NOT PRESERVE"),
		"@.sql": dumpedEvent("dump-file", "AT 'x' ON COMPLETION NOT PRESERVE"), "empty.sql": "",
	})))
	if err != nil || !strings.HasPrefix(got, "USE `app`;\nDELIMITER ;;\n") || !strings.HasSuffix(got, "DELIMITER ;\n") {
		t.Fatalf("got %q (%v)", got, err)
	}
	for _, name := range []string{"kept", "daily", "table-file", "dump-file"} {
		if strings.Contains(got, "`"+name+"`") {
			t.Errorf("%s is made again: %q", name, got)
		}
	}
}

func TestADumpsEventsThatCannotBeReadFail(t *testing.T) {
	whole := dumpArchive(t, map[string]string{"app.sql": "USE `app`;\n" + dumpedEvent("once", "AT 'x' ON COMPLETION NOT PRESERVE")})
	for name, dump := range map[string][]byte{
		"cut off":    whole[:600],
		"not a dump": []byte(strings.Repeat("no tar at all ", 100)),
		"huge":       dumpArchive(t, map[string]string{"app.sql": "-- begin event x\n" + strings.Repeat("x", onceEventsLimit+1)}),
	} {
		if _, err := onceEventStatements(bytes.NewReader(dump)); err == nil {
			t.Errorf("%s was taken for a whole dump", name)
		}
	}
	if got, err := onceEventStatements(bytes.NewReader(nil)); got != "" || err != nil {
		t.Errorf("an empty object: %q %v", got, err)
	}
}

func TestOneTimeEventsAreMadeWithTheClockAtTheDump(t *testing.T) {
	lab := newMySQLAdapterLab(t, sourceKeys()...)
	key := sourceKeys()[3]
	lab.files.put(key, dumpArchive(t, map[string]string{"app.sql": "USE `app`;\n" + dumpedEvent("once", "AT 'x' ON COMPLETION NOT PRESERVE")}))
	var sent []string
	run := func(_ context.Context, statements string) (string, error) {
		sent = append(sent, statements)
		return "", nil
	}
	tail := &mysqlTail{dumpKey: key, dumpedAt: time.Date(2026, 10, 11, 6, 0, 5, 0, time.UTC)}
	if err := lab.adapter.remakeOnceEvents(context.Background(), run, tail); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 || !strings.HasPrefix(sent[0], "SET NAMES utf8mb4;\nSET TIMESTAMP = 1791698400;\nUSE `app`;\n") {
		t.Fatalf("sent %q", sent)
	}
	// A server that refuses them, a user without the right among the reasons, stops the restore before the replay.
	refused := errors.New("ERROR 1044 (42000): Access denied")
	err := lab.adapter.remakeOnceEvents(context.Background(), func(context.Context, string) (string, error) { return "", refused }, tail)
	if !errors.Is(err, refused) {
		t.Errorf("err %v", err)
	}
}

// The restore itself makes them again before it sends the first later change.
func TestARestoreMakesTheDumpsOneTimeEventsBeforeItReplays(t *testing.T) {
	lab := newMySQLShipLab(t)
	lab.ship(t)
	target, err := lab.adapter.InPlaceRecoveryTarget(context.Background(), lab.source, halfPastTwelve())
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range sourceKeys() {
		if strings.HasSuffix(key, "20261011-120000/dump.tar") {
			lab.files.put(key, dumpArchive(t, map[string]string{"app.sql": "USE `app`;\n" + dumpedEvent("once", "AT 'x' ON COMPLETION NOT PRESERVE")}))
		}
	}
	if err := lab.adapter.ReplaceDatabase(context.Background(), lab.source, target); err != nil {
		t.Fatal(err)
	}
	made := slices.IndexFunc(lab.pods.steps, func(s string) bool { return strings.Contains(s, "SET TIMESTAMP") })
	replayed := slices.IndexFunc(lab.pods.steps, func(s string) bool { return strings.Contains(s, "mysqlbinlog") })
	if made < 0 || replayed < made {
		t.Errorf("made at step %d, replayed at step %d", made, replayed)
	}
}
