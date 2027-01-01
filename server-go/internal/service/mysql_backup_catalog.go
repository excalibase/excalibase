package service

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// A MySQL project's backups are what MOCO wrote under its prefix: one
// directory per run named by its time, holding the dump of that run and,
// once the next run has happened, the binlogs from this run to that one.
// So a point can be restored only between the first and the last run.

// ErrRestoreTargetInvalid marks a restore target the project's backups
// cannot reach; the message says what can.
var ErrRestoreTargetInvalid = errors.New("invalid restore target")

// RestoreTargetError is a refused restore target, written for the caller.
type RestoreTargetError struct{ Message string }

func (e *RestoreTargetError) Error() string { return e.Message }

func (e *RestoreTargetError) Is(target error) bool { return target == ErrRestoreTargetInvalid }

// RestoreWindow is the span a point-in-time restore can reach.
type RestoreWindow struct {
	Earliest time.Time `json:"earliest"`
	Latest   time.Time `json:"latest"`
	// Gaps are the stretches inside the span that no time can be restored to (EXC-1268).
	Gaps []RestoreGap `json:"gaps,omitempty"`
}

// RestoreGap is a stretch after From and before To whose changes were not saved.
type RestoreGap struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

func (w RestoreWindow) String() string {
	said := "point-in-time within the backup window: " + w.Earliest.UTC().Format(time.RFC3339) + " – " + w.Latest.UTC().Format(time.RFC3339)
	for _, gap := range w.Gaps {
		said += ", except after " + gap.From.UTC().Format(time.RFC3339) + " and before " + gap.To.UTC().Format(time.RFC3339)
	}
	return said
}

// unsavedRefusal refuses a time after base whose changes were not saved: they were saved up to through, and
// next, zero where there is none, is when the backup after it began.
func unsavedRefusal(base backupSpan, point, through, next time.Time) *RestoreTargetError {
	last := base.offer(through)
	if last == "" {
		last = base.itself()
	}
	said := fmt.Sprintf("%s cannot be reached: the changes made after %s were not saved. Choose %s",
		point.UTC().Format(time.RFC3339), through.UTC().Format(time.RFC3339), last)
	if !next.IsZero() {
		said += ", or exactly the backup of " + string(backupSpan{began: next}.itself())
	}
	return &RestoreTargetError{said}
}

// mysqlSavedThrough is how far the changes after a run were saved.
func mysqlSavedThrough(run mysqlBackup, marks map[string]mysqlShipMark) time.Time {
	if mark, ok := marks[run.ID]; ok && mark.Through.After(run.At) {
		return mark.Through
	}
	return run.At
}

// mysqlBackup is one MOCO run.
type mysqlBackup struct {
	ID     string
	At     time.Time
	Dump   bool
	Binlog bool
	// DumpStored is the store's date of the dump, which is packed once it is whole.
	DumpStored time.Time
	Keys       []string
	// Size is the bytes the run's directory holds.
	Size int64
	// BinlogSize is that of MOCO's binlogs among them.
	BinlogSize int64
	// Shipped are the binlogs the platform shipped after the run, by file
	// name, and ShipMark the key of how far they reach (EXC-587).
	Shipped  map[string]StoredObject
	ShipMark string
	// Discarded is a copy of a database a restore removed: it is restored only by name (EXC-1268).
	Discarded bool
}

func (b mysqlBackup) span() backupSpan { return backupSpan{began: b.At, stored: b.DumpStored} }

// readMySQLBackups groups the keys under prefix into runs, oldest first.
func readMySQLBackups(keys []string, prefix string) []mysqlBackup {
	objects := make([]StoredObject, 0, len(keys))
	for _, key := range keys {
		objects = append(objects, StoredObject{Key: key})
	}
	return readMySQLBackupObjects(objects, prefix)
}

// readMySQLBackupObjects groups the objects under prefix into runs, oldest
// first. Anything not in a run's directory is ignored, as MOCO's restore does.
func readMySQLBackupObjects(objects []StoredObject, prefix string) []mysqlBackup {
	runs := map[string]*mysqlBackup{}
	for _, object := range objects {
		key := object.Key
		rest := strings.TrimPrefix(key, prefix)
		if shipped, ok := strings.CutPrefix(rest, mysqlShippedDir+"/"); ok {
			addShippedObject(runs, shipped, object)
			continue
		}
		// A measured log's record goes with its run when retention removes it.
		if record, ok := strings.CutPrefix(rest, replayRecordDir+"/"); ok {
			directory, _, _ := strings.Cut(record, "/")
			if run := mysqlRunOf(runs, directory); run != nil {
				run.Keys = append(run.Keys, key)
			}
			continue
		}
		directory, file, ok := strings.Cut(rest, "/")
		if !ok || strings.Contains(file, "/") {
			continue
		}
		run := mysqlRunOf(runs, directory)
		if run == nil {
			continue
		}
		run.add(file, object)
	}
	backups := make([]mysqlBackup, 0, len(runs))
	for _, run := range runs {
		backups = append(backups, *run)
	}
	sort.Slice(backups, func(i, j int) bool { return backups[i].At.Before(backups[j].At) })
	return backups
}

// add counts a file of the run's own directory in.
func (b *mysqlBackup) add(file string, object StoredObject) {
	b.Keys = append(b.Keys, object.Key)
	b.Size += object.Size
	switch file {
	case k8s.MOCODumpFile:
		b.Dump, b.DumpStored = true, object.Written
	case k8s.MOCOBinlogFile:
		b.Binlog, b.BinlogSize = true, object.Size
	}
}

// mysqlRunOf is the run a directory names, nil when it names none.
func mysqlRunOf(runs map[string]*mysqlBackup, directory string) *mysqlBackup {
	when, err := time.Parse(k8s.MOCOBackupTimeFormat, directory)
	if err != nil {
		return nil
	}
	run, seen := runs[directory]
	if !seen {
		run = &mysqlBackup{ID: directory, At: when}
		runs[directory] = run
	}
	return run
}

// addShippedObject files "<run>/<file>" under its run: a shipped binlog or
// the run's ship mark. Its keys go with the run when retention removes it.
func addShippedObject(runs map[string]*mysqlBackup, shipped string, object StoredObject) {
	directory, file, ok := strings.Cut(shipped, "/")
	if !ok || strings.Contains(file, "/") {
		return
	}
	run := mysqlRunOf(runs, directory)
	if run == nil {
		return
	}
	run.Keys = append(run.Keys, object.Key)
	if file == mysqlShipMarkFile {
		run.ShipMark = object.Key
		return
	}
	name, gzipped := strings.CutSuffix(file, ".gz")
	if _, err := binlogIndex(name); err != nil || !gzipped {
		return
	}
	if run.Shipped == nil {
		run.Shipped = map[string]StoredObject{}
	}
	run.Shipped[name] = object
}

// completedMySQLBackups are the runs whose dump is in the bucket.
func completedMySQLBackups(backups []mysqlBackup) []mysqlBackup {
	completed := make([]mysqlBackup, 0, len(backups))
	for _, backup := range backups {
		if backup.Dump {
			completed = append(completed, backup)
		}
	}
	return completed
}

// keptMySQLBackups are the runs a time can lead to.
func keptMySQLBackups(backups []mysqlBackup) []mysqlBackup {
	return slices.DeleteFunc(slices.Clone(backups), func(backup mysqlBackup) bool { return backup.Discarded })
}

// mysqlRestoreWindow reaches from the first run to the newest run or, past
// it, to the last ship of that run's binlogs (EXC-587).
func mysqlRestoreWindow(backups []mysqlBackup, marks map[string]mysqlShipMark) (RestoreWindow, bool) {
	completed := keptMySQLBackups(completedMySQLBackups(backups))
	if len(completed) == 0 {
		return RestoreWindow{}, false
	}
	newest := completed[len(completed)-1]
	window := RestoreWindow{Earliest: completed[0].At, Latest: mysqlSavedThrough(newest, marks)}
	for i, run := range completed[:len(completed)-1] {
		through, next := mysqlSavedThrough(run, marks), completed[i+1].At
		if !run.Binlog && through.Before(next) {
			window.Gaps = append(window.Gaps, RestoreGap{From: through, To: next})
		}
	}
	return window, true
}

// resolveMySQLRestorePoint is the time a restore asks for: a backup's own
// time, a time inside the window, or the newest backup when nothing is named.
// running is when each backup began that still runs.
func resolveMySQLRestorePoint(backups []mysqlBackup, marks map[string]mysqlShipMark, req domain.RestoreRequest, running ...time.Time) (time.Time, error) {
	if req.TargetXID != "" || req.TargetLSN != "" || req.TargetName != "" {
		return time.Time{}, &RestoreTargetError{"a MySQL project restores to a time only; transaction ids, LSNs and restore point names are Postgres targets"}
	}
	completed := completedMySQLBackups(backups)
	window, ok := mysqlRestoreWindow(completed, marks)
	if !ok && req.BackupID == "" {
		return time.Time{}, &RestoreTargetError{"this project has no completed backup to restore from yet"}
	}
	switch {
	case req.BackupID != "":
		for _, backup := range completed {
			if backup.ID == req.BackupID {
				return backup.At, nil
			}
		}
		return time.Time{}, unknownBackup(req.BackupID)
	case req.TargetTime != nil:
		return pointInWindow(keptMySQLBackups(completed), marks, window, req.TargetTime.Time, mysqlRunning{running, req.InPlace()})
	}
	return window.Latest, nil
}

// pointInWindow accepts a time MOCO can reach: a run's own time, a time
// after a run whose binlogs reach to the next one, or a time the binlogs
// shipped after the run reach. MOCO reads it to the second.
func pointInWindow(completed []mysqlBackup, marks map[string]mysqlShipMark, window RestoreWindow, wanted time.Time, running mysqlRunning) (time.Time, error) {
	point := wanted.UTC().Truncate(time.Second)
	if point.Before(window.Earliest) || point.After(window.Latest) {
		return time.Time{}, &RestoreTargetError{fmt.Sprintf("%s is outside the %s", point.Format(time.RFC3339), window)}
	}
	base, next := mysqlBaseOf(completed, point)
	reached := func(moment time.Time) bool {
		from, _ := mysqlBaseOf(completed, moment)
		return from.span().serves(moment) && mysqlSaved(from, marks, moment) && running.near(from, moment).IsZero()
	}
	if !base.span().serves(point) {
		return time.Time{}, base.span().unsureRefusal(point, next, reached)
	}
	if !mysqlSaved(base, marks, point) {
		return time.Time{}, unsavedRefusal(base.span(), point, mysqlSavedThrough(base, marks), next)
	}
	if began := running.near(base, point); !began.IsZero() {
		return time.Time{}, base.span().unfinishedRefusal(point, began, running.past(began), reached)
	}
	return point, nil
}

// mysqlBaseOf is the backup MOCO restores point from, the newest begun by then, and when the one after it began.
func mysqlBaseOf(completed []mysqlBackup, point time.Time) (base mysqlBackup, next time.Time) {
	for _, backup := range completed {
		if backup.At.After(point) {
			return base, backup.At
		}
		base = backup
	}
	return base, time.Time{}
}

// mysqlSaved is whether every change from base up to point was saved.
func mysqlSaved(base mysqlBackup, marks map[string]mysqlShipMark, point time.Time) bool {
	return base.Binlog || !mysqlSavedThrough(base, marks).Before(point)
}

// expiredMySQLBackups are the runs retention removes: everything older than
// the newest run at or before cutoff, which stays so the window still
// reaches back to the cutoff. The newest run is never among them.
func expiredMySQLBackups(backups []mysqlBackup, cutoff time.Time) []mysqlBackup {
	keep := -1
	for i, backup := range backups {
		if backup.At.After(cutoff) {
			break
		}
		keep = i
	}
	if keep <= 0 {
		return nil
	}
	return append([]mysqlBackup(nil), backups[:keep]...)
}
