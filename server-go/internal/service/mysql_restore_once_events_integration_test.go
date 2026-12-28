//go:build integration

package service

import (
	"context"
	"strings"
	"testing"
	"time"
)

// EXC-1394: a one-time event is in the backup, is changed or dropped afterwards, and is past its time when it is
// restored. The server's load discards it; the replayed change must still find it, and it must never run.
//
// Run: go test -tags=integration ./internal/service/ -run TestMySQLReplayOfAOneTimeEventOnARealServer -v

// oddEvent is a name of the longest length with what a shell, SQL and a dump could trip on.
var oddEvent = "o`d d'\"$x\\é" + strings.Repeat("n", 64-11)

// shellDumpedEvent is how MySQL Shell's dump writes an event into its schema's file.
func shellDumpedEvent(name, create string) string {
	return "-- begin event `app`.`" + name + "`\n/*!50106 DROP EVENT IF EXISTS `" + name + "` */;\nDELIMITER ;;\n" +
		"/*!50003 SET @saved_time_zone      = @@time_zone */ ;;\n/*!50003 SET time_zone             = '+00:00' */ ;;\n" +
		"/*!50106 " + create + " */ ;;\n/*!50003 SET time_zone             = @saved_time_zone */ ;;\n" +
		"-- end event `app`.`" + name + "`\n\nDELIMITER ;\n"
}

type dumpedOnce struct{ name, definer, schedule, status string }

func (e dumpedOnce) create(at string) string {
	return "CREATE " + e.definer + "EVENT IF NOT EXISTS `" + e.name + "` ON SCHEDULE " +
		strings.ReplaceAll(e.schedule, "{at}", at) + " " + e.status + " DO INSERT INTO app.log (note) VALUES ('ran')"
}

const eventsNow = "SELECT IFNULL(GROUP_CONCAT(EVENT_NAME, ' ', STATUS, ' ', IFNULL(YEAR(COALESCE(EXECUTE_AT, ENDS)), '-') " +
	"ORDER BY EVENT_NAME SEPARATOR ', '), '-') FROM information_schema.EVENTS WHERE EVENT_SCHEMA = 'app'"

func once(name string) dumpedOnce {
	return dumpedOnce{name: name, schedule: "AT '{at}' ON COMPLETION NOT PRESERVE", status: "ENABLE"}
}

func TestMySQLReplayOfAOneTimeEventOnARealServer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	pod := startWatchedServer(ctx, t)
	year := time.Now().UTC().Format("2006")
	odd := once(strings.ReplaceAll(oddEvent, "`", "``"))
	odd.definer = "DEFINER=`gone`@`%` "
	ends := once("ends")
	ends.schedule = "EVERY 1 DAY STARTS '2026-01-01 00:00:00' ENDS '{at}' ON COMPLETION NOT PRESERVE"
	kept := once("kept")
	kept.schedule = "AT '{at}' ON COMPLETION PRESERVE"
	off := once("off")
	off.status = "DISABLE"
	moved := func(name string) string {
		return "ALTER EVENT app.`" + name + "` ON SCHEDULE AT '2037-01-01 00:00:00'"
	}
	for _, tc := range []struct {
		name    string
		events  []dumpedOnce
		changes []string
		want    string
		// The backup was taken this long after the events were made: past their time when it is set.
		later time.Duration
	}{
		{"dropped", []dumpedOnce{once("once")}, []string{"DROP EVENT app.once"}, "-", 0},
		{"moved", []dumpedOnce{once("once")}, []string{moved("once")}, "once ENABLED 2037", 0},
		{"made again under its name", []dumpedOnce{once("once")},
			[]string{"DROP EVENT app.once", "CREATE EVENT app.once ON SCHEDULE AT '2036-01-01 00:00:00' DO SELECT 2"}, "once ENABLED 2036", 0},
		{"one dropped and one moved", []dumpedOnce{once("a"), once("b")}, []string{"DROP EVENT app.a", moved("b")}, "b ENABLED 2037", 0},
		{"an odd and long name, its definer gone", []dumpedOnce{odd}, []string{moved(odd.name)}, oddEvent + " ENABLED 2037", 0},
		{"a repeating event that ended", []dumpedOnce{ends}, []string{"DROP EVENT app.ends"}, "-", 0},
		{"kept after completion", []dumpedOnce{kept}, []string{"ALTER EVENT app.kept DISABLE"}, "kept DISABLED " + year, 0},
		{"left alone, due after the point", []dumpedOnce{once("once")}, nil, "-", 0},
		{"left alone and switched off", []dumpedOnce{off}, nil, "off DISABLED " + year, 0},
		{"switched off, past its time before the backup, then dropped", []dumpedOnce{off}, []string{"DROP EVENT app.off"}, "-", time.Hour},
		{"switched off, past its time before the backup, left alone", []dumpedOnce{off}, nil, "off DISABLED " + year, time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			restoredEvents(ctx, t, pod, tc.events, tc.changes, tc.want, tc.later)
		})
	}
}

// restoredEvents makes the events, changes them, loads and replays after their time, and reads what is there.
func restoredEvents(ctx context.Context, t *testing.T, pod containerPod, inBackup []dumpedOnce, changed []string, want string, later time.Duration) {
	t.Helper()
	at := pod.sql(ctx, t, "SET GLOBAL read_only = OFF; SET GLOBAL event_scheduler = OFF; SELECT NOW() + INTERVAL 6 SECOND")
	var made []string
	var dumped strings.Builder
	dumped.WriteString("USE `app`;\n\n")
	for _, event := range inBackup {
		if len(made) == 0 {
			made = append(made, "SET NAMES utf8mb4")
		}
		made = append(made, strings.Replace(event.create(at), "EVENT IF NOT EXISTS `", "EVENT IF NOT EXISTS app.`", 1))
		dumped.WriteString(shellDumpedEvent(event.name, event.create(at)))
	}
	dumpedAt := time.Now().Add(later)
	changes := append(append([]string{}, changed...), "INSERT INTO app.log (note) VALUES ('customer')")
	archive := recorded(ctx, t, pod, append(append(strings.Split(windowBase, "; ")[1:], made...),
		append([]string{"RESET BINARY LOGS AND GTIDS", "SET NAMES utf8mb4", "SET @@GLOBAL.gtid_purged = CONCAT(@@server_uuid, ':1-1000000')"}, changes...)...))
	time.Sleep(7 * time.Second)
	// The load, after the events' time.
	pod.sql(ctx, t, windowBase+"; "+strings.Join(made, "; "))
	pod.sql(ctx, t, "SET GLOBAL event_scheduler = ON")
	pod.sql(ctx, t, "SET GLOBAL super_read_only = ON")
	events, err := openAsThePlatform(ctx, pod)
	if err != nil {
		t.Fatal(err)
	}
	// Twice, as a restore that stopped after it and runs again.
	makeAgain(ctx, t, pod, dumped.String(), dumpedAt)
	makeAgain(ctx, t, pod, dumped.String(), dumpedAt)
	if err := replayOpened(ctx, t, pod, archive, time.Minute, events); err != nil {
		t.Fatalf("the replay failed: %v", err)
	}
	time.Sleep(2 * time.Second)
	got := pod.sql(ctx, t, eventsNow)
	// The client prints a backslash doubled and, unasked, in Latin-1.
	if got != strings.NewReplacer(`\`, `\\`, "é", "\xe9").Replace(want) {
		t.Errorf("events %q, want %q", got, want)
	}
	if rows := pod.sql(ctx, t, "SELECT GROUP_CONCAT(note ORDER BY id) FROM app.log"); rows != "base,old,customer" {
		t.Errorf("rows %q: an event ran or a change is missing", rows)
	}
}

// makeAgain is the product's own reading of the dump, run on the server.
func makeAgain(ctx context.Context, t *testing.T, pod containerPod, schema string, dumpedAt time.Time) {
	t.Helper()
	lab := newMySQLAdapterLab(t, sourceKeys()...)
	lab.adapter.SetPodStreamer(pod)
	lab.files.put(sourceKeys()[3], dumpArchive(t, map[string]string{"app.sql": schema}))
	run := func(ctx context.Context, statements string) (string, error) {
		return lab.adapter.mysqlBatch(ctx, "", "", statements)
	}
	if err := lab.adapter.remakeOnceEvents(ctx, run, &mysqlTail{dumpKey: sourceKeys()[3], dumpedAt: dumpedAt}); err != nil {
		t.Fatal(err)
	}
}
