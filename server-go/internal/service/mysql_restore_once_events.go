package service

import (
	"archive/tar"
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"
	"time"
)

// EXC-1394: MySQL drops a one-time event whose time is past as it is made. A dump loaded after that time comes
// back without it, and the replay of a later DROP or ALTER EVENT then stops with ERROR 1539. Before a replay such
// events are made again from the dump, on a session whose clock stands at the dump. The replay brings every later
// change. What is then past its time goes again before events are on (mysqlPastEventsShell), so none of it runs.

// onceEventsLimit bounds the statements kept in memory: far past any real set of events.
const onceEventsLimit = 32 << 20

const (
	dumpEventBegins = "-- begin event "
	dumpEventEnds   = "-- end event "
)

// remakeOnceEvents runs on the replay's server the one-time events of the backup the replay starts from.
func (a *MySQLBackupAdapter) remakeOnceEvents(ctx context.Context, run mysqlRunner, tail *mysqlTail) error {
	if tail.dumpKey == "" {
		return nil
	}
	store, objects, err := a.openReadWriter(ctx)
	if err != nil {
		return err
	}
	dump, err := a.bounded(objects).Download(ctx, store.Bucket, tail.dumpKey)
	if err != nil {
		return fmt.Errorf("read the backup's events: %w", err)
	}
	defer dump.Close()
	statements, err := onceEventStatements(dump)
	if err != nil {
		return fmt.Errorf("read the backup's events: %w", err)
	}
	if statements == "" {
		return nil
	}
	clock := "SET TIMESTAMP = " + strconv.FormatInt(clockBefore(statements, tail.dumpedAt), 10) + ";\n"
	// The dump's files are UTF-8; each event then names the character set it was made in.
	if _, err := run(ctx, "SET NAMES utf8mb4;\n"+clock+statements); err != nil {
		return fmt.Errorf("make the backup's one-time events again: %w", err)
	}
	return nil
}

// onceEventMargin is kept between the load's clock and an event's time, which is in the event's own zone.
const onceEventMargin = 48 * time.Hour

// clockBefore is what the events are made at: the dump's time, or earlier where one of them names an earlier time.
// One switched off is kept by its server long after its time, and is dropped as it is made on a later clock.
func clockBefore(statements string, dumpedAt time.Time) int64 {
	clock := heldByDumpAt(dumpedAt)
	for _, found := range dumpedEventTime.FindAllStringSubmatch(statements, -1) {
		if at, err := time.Parse(mysqlbinlogTimeFormat, found[1]); err == nil && at.Add(-onceEventMargin).Before(clock) {
			clock = at.Add(-onceEventMargin)
		}
	}
	// The server takes no time before 1970.
	return max(clock.Unix(), 1)
}

// onceEventStatements is what MySQL Shell's dump.tar holds of one-time events that are dropped once they ran:
// each schema's file, `dump/<schema>.sql`, writes every event between a begin and an end line.
func onceEventStatements(dump io.Reader) (string, error) {
	var all strings.Builder
	archive := tar.NewReader(dump)
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			return all.String(), nil
		}
		if err != nil {
			return "", err
		}
		// A table's files have an @ in their names, as the dump's own have.
		name := path.Base(header.Name)
		if !strings.HasSuffix(name, ".sql") || strings.Contains(name, "@") {
			continue
		}
		if err := schemaOnceEvents(bufio.NewReader(archive), &all); err != nil {
			return "", fmt.Errorf(whatFailedFormat, header.Name, err)
		}
	}
}

// schemaOnceEvents adds to all what one schema's file makes of such events.
func schemaOnceEvents(file *bufio.Reader, all *strings.Builder) error {
	var use, ends string
	var event strings.Builder
	for {
		line, err := file.ReadString('\n')
		switch {
		case ends == "" && strings.HasPrefix(line, "USE "):
			use = line
		case ends == "" && strings.HasPrefix(line, dumpEventBegins):
			ends = dumpEventEnds + strings.TrimPrefix(line, dumpEventBegins)
		case ends != "" && line == ends:
			if isOnceEvent(event.String()) {
				all.WriteString(use + event.String() + "DELIMITER ;\n")
			}
			ends = ""
			event.Reset()
		case ends != "":
			event.WriteString(line)
		}
		if all.Len()+event.Len() > onceEventsLimit {
			return errors.New("its events are larger than can be read")
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// isOnceEvent is whether MySQL throws the event away once its time, or that of its end, is past.
func isOnceEvent(statements string) bool {
	return strings.Contains(statements, " ON COMPLETION NOT PRESERVE ") &&
		(strings.Contains(statements, " ON SCHEDULE AT ") || strings.Contains(statements, " ENDS '"))
}

// mysqlPastEventsShell defines past_events_gone for a script with a mysql client in $client. It drops what a
// load on the real clock would not hold: events past their time that are not kept and would run once events are
// on. One switched off stays, as it cannot run. Names are quoted by the server, never by the shell.
const mysqlPastEventsShell = `past_events_gone() {
  "${client[@]}" --default-character-set=utf8mb4 --batch --raw --skip-column-names <<'SQL' | "${client[@]}" --default-character-set=utf8mb4
SELECT CONCAT('DROP EVENT IF EXISTS ` + "`" + `', REPLACE(EVENT_SCHEMA, '` + "`" + `', '` + "`" + `` + "`" + `'), '` + "`" + `.` + "`" + `', REPLACE(EVENT_NAME, '` + "`" + `', '` + "`" + `` + "`" + `'), '` + "`" + `;')
FROM information_schema.EVENTS WHERE ON_COMPLETION = 'NOT PRESERVE' AND STATUS = 'ENABLED'
AND CONVERT_TZ(COALESCE(EXECUTE_AT, ENDS), TIME_ZONE, '+00:00') <= UTC_TIMESTAMP();
SQL
}`
