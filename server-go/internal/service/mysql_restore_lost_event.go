package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"regexp"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-1394: where MOCO replays the changes itself, nothing of ours runs between its load and its replay, so a
// one-time event of the backup that was changed or dropped afterwards stops it (ERROR 1539). The log that says so
// is MOCO's; the customer is told which event it may be and which time needs no replay.

// RestoreOnceEventFormat is RestorePutBackFormat where MOCO's restore failed over such a backup.
const RestoreOnceEventFormat = RestorePutBackFormat + ". " + onceEventAdvice

const onceEventAdvice = "If the one-time event %s was changed or dropped after that backup, this time cannot " +
	"be restored: restore to the backup's own time, %s, instead"

// onceEventLost is a failed restore that such an event may explain.
type onceEventLost struct {
	event, backupAt string
	cause           error
}

func (e *onceEventLost) Error() string { return e.sentence() + ": " + e.cause.Error() }

func (e *onceEventLost) Unwrap() error { return e.cause }

func (e *onceEventLost) sentence() string {
	return "the restore did not complete. " + fmt.Sprintf(onceEventAdvice, e.event, e.backupAt)
}

// nameLostEvent adds to a failed MOCO restore the event that may have stopped it. It returns cause as it is when
// MOCO's job did not fail, replayed nothing, or the backup holds no such event.
func (a *MySQLBackupAdapter) nameLostEvent(ctx context.Context, source *domain.DatabaseInstance, point time.Time, cause error) error {
	if !errors.Is(cause, provisioner.ErrRestoreJobFailed) {
		return cause
	}
	backups, err := a.backups(ctx, source)
	if err != nil {
		log.Printf("restore %s: look for a one-time event: %v", source.ProjectID, err)
		return cause
	}
	var base mysqlBackup
	for _, backup := range completedMySQLBackups(backups) {
		if !backup.Discarded && !backup.At.After(point) {
			base = backup
		}
	}
	if !base.Binlog || base.At.Equal(point) {
		return cause
	}
	statements, err := a.dumpedOnceEvents(ctx, mysqlDumpKey(base))
	if err != nil {
		log.Printf("restore %s: look for a one-time event: %v", source.ProjectID, err)
		return cause
	}
	event := firstPastEvent(statements, time.Now())
	if event == "" {
		return cause
	}
	return &onceEventLost{event: event, backupAt: base.At.UTC().Format(time.RFC3339), cause: cause}
}

func (a *MySQLBackupAdapter) dumpedOnceEvents(ctx context.Context, dumpKey string) (string, error) {
	if dumpKey == "" {
		return "", nil
	}
	store, objects, err := a.openReadWriter(ctx)
	if err != nil {
		return "", err
	}
	var dump io.ReadCloser
	if dump, err = a.bounded(objects).Download(ctx, store.Bucket, dumpKey); err != nil {
		return "", err
	}
	defer dump.Close()
	return onceEventStatements(dump)
}

var (
	dumpedEventTime = regexp.MustCompile(`(?: ON SCHEDULE AT| ENDS) '(\d{4}-\d\d-\d\d \d\d:\d\d:\d\d)'`)
	// What a stored failure sentence may carry of a name the customer chose.
	unshownInName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)
)

// firstPastEvent names, as schema.event, the first dumped event whose time is before now. The dumped time is in
// the event's own zone and read as UTC: it only chooses which event the advice names.
func firstPastEvent(statements string, now time.Time) string {
	for _, block := range strings.Split(statements, "DELIMITER ;\n") {
		at := dumpedEventTime.FindStringSubmatch(block)
		if at == nil {
			continue
		}
		when, err := time.Parse(mysqlbinlogTimeFormat, at[1])
		if err != nil || when.After(now) {
			continue
		}
		schema := strings.Trim(strings.TrimSuffix(strings.TrimPrefix(lineStarting(block, "USE "), "USE "), ";"), "`")
		_, name, _ := strings.Cut(lineStarting(block, "/*!50106 DROP EVENT IF EXISTS "), "EXISTS `")
		name, _, _ = strings.Cut(name, "` */")
		return unshownInName.ReplaceAllString(schema+"."+name, "-")
	}
	return ""
}

func lineStarting(text, prefix string) string {
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, prefix) {
			return line
		}
	}
	return ""
}
