package service

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// A restore to a point past the newest run MOCO can reach by itself is
// MOCO's restore of that run, then the binlogs shipped after it replayed on
// the new primary up to the point (EXC-587). GTIDs skip what the dump holds.

const mysqlReplayDir = "/tmp/excalibase-replay"

// mysqlTail is the shipped binlogs a restore replays after MOCO's.
type mysqlTail struct {
	files  []StoredObject
	stopAt time.Time
	// events is the event scheduler as it was before the server took writes; empty has the script read it.
	events string
	// dumpKey is the backup's dump, taken at dumpedAt, that the replay starts from.
	dumpKey  string
	dumpedAt time.Time
}

// catalog is the project's runs and, for every run whose binlogs MOCO has
// not written, how far the binlogs shipped after it reach.
func (a *MySQLBackupAdapter) catalog(ctx context.Context, inst *domain.DatabaseInstance) ([]mysqlBackup, map[string]mysqlShipMark, error) {
	backups, err := a.backups(ctx, inst)
	if err != nil {
		return nil, nil, err
	}
	if err := a.markDiscarded(ctx, inst, backups); err != nil {
		return nil, nil, err
	}
	marks := map[string]mysqlShipMark{}
	var store *domain.S3Credentials
	var objects mysqlObjectStore
	for _, backup := range completedMySQLBackups(backups) {
		if backup.Binlog || backup.ShipMark == "" {
			continue
		}
		if objects == nil {
			if store, objects, err = a.openReadWriter(ctx); err != nil {
				return nil, nil, err
			}
		}
		mark, err := readMySQLShipMark(ctx, objects, store.Bucket, backup.ShipMark)
		if err != nil {
			return nil, nil, err
		}
		if mark.Run != backup.ID {
			return nil, nil, fmt.Errorf("ship mark %s names run %s", backup.ShipMark, mark.Run)
		}
		marks[backup.ID] = mark
	}
	return backups, marks, nil
}

// markDiscarded marks the runs that copied a database a restore then removed.
func (a *MySQLBackupAdapter) markDiscarded(ctx context.Context, inst *domain.DatabaseInstance, backups []mysqlBackup) error {
	copies, _ := sinceRestore(inst.RollbackLog)
	removed := false
	for _, kind := range copies {
		removed = removed || kind == restoreCopyChecked
	}
	if !removed {
		return nil
	}
	jobs, err := a.backupJobs(ctx, inst)
	if err != nil {
		return err
	}
	listed, err := a.manualRuns(ctx, inst.ProjectID, completedMySQLBackups(backups), jobs)
	if err != nil {
		return err
	}
	for i := range backups {
		backups[i].Discarded = copies[listed[backups[i].ID]] == restoreCopyChecked
	}
	return nil
}

// mysqlRestoreAt is where MOCO restores to for point and the tail replayed
// after it, nil when MOCO reaches the point itself.
func mysqlRestoreAt(backups []mysqlBackup, marks map[string]mysqlShipMark, point time.Time) (time.Time, *mysqlTail, error) {
	var base mysqlBackup
	var next time.Time
	for _, backup := range completedMySQLBackups(backups) {
		if backup.Discarded && !backup.At.Equal(point) {
			continue
		}
		if backup.At.After(point) {
			next = backup.At
			break
		}
		base = backup
	}
	if base.ID == "" {
		return time.Time{}, nil, &RestoreTargetError{fmt.Sprintf("no backup was taken by %s", point.UTC().Format(time.RFC3339))}
	}
	if base.At.Equal(point) || base.Binlog {
		return point, nil, nil
	}
	mark, ok := marks[base.ID]
	if ok && mark.Gap && mark.Through.Before(point) {
		return time.Time{}, nil, unsavedRefusal(base.span(), point, mark.Through, next)
	}
	if !ok || mark.Through.Before(point) {
		return time.Time{}, nil, unsavedRefusal(base.span(), point, mysqlSavedThrough(base, marks), next)
	}
	names, err := binlogRange(mark.FirstBinlog, mark.NextBinlog)
	if err != nil {
		return time.Time{}, nil, err
	}
	tail := &mysqlTail{stopAt: point, dumpedAt: base.At, dumpKey: mysqlDumpKey(base)}
	for _, name := range names {
		object, ok := base.Shipped[name]
		if !ok {
			log.Printf("restore to %s: uploaded binlog %s after backup %s is missing", point.UTC().Format(time.RFC3339), name, base.ID)
			return time.Time{}, nil, unsavedRefusal(base.span(), point, base.At, next)
		}
		tail.files = append(tail.files, object)
	}
	return base.At, tail, nil
}

// mysqlDumpKey is the object that holds a run's dump.
func mysqlDumpKey(run mysqlBackup) string {
	for _, key := range run.Keys {
		if path.Base(key) == k8s.MOCODumpFile {
			return key
		}
	}
	return ""
}

// replayTail replays the tail on the project's primary through MOCO's admin.
func (a *MySQLBackupAdapter) replayTail(ctx context.Context, namespace, projectID string, tail *mysqlTail) error {
	if tail == nil {
		return nil
	}
	if a.streamer == nil {
		return errors.New("replaying shipped binlogs needs pod exec, which is not wired")
	}
	names := domain.NewInfraNames(projectID)
	cluster, err := a.kube.GetCRD(ctx, k8s.MOCOClusterGVR, namespace, k8s.MySQLClusterName(names))
	if err != nil {
		return fmt.Errorf("read the restored cluster: %w", err)
	}
	store, objects, err := a.openReadWriter(ctx)
	if err != nil {
		return err
	}
	restored := &domain.DatabaseInstance{ProjectID: projectID, Namespace: namespace, Infra: names}
	defer a.keepReplayRoom(ctx, restored, cluster)()
	reader, writer := io.Pipe()
	go func() { writer.CloseWithError(writeMySQLTailArchive(ctx, objects, store.Bucket, tail.files, writer)) }()
	run, err := newMySQLReplayRun()
	if err != nil {
		_ = reader.CloseWithError(err)
		return err
	}
	watch := replayWatch{namespace: namespace, pod: k8s.MySQLPrimaryPod(cluster), run: run, events: tail.events}
	execCtx, giveUp := context.WithCancel(ctx)
	stream := &replayExec{done: make(chan struct{})}
	go func() {
		defer close(stream.done)
		cmd := mysqlReplayCommand("bash", watch.run, mysqlReplayScript(tail))
		stream.err = a.streamer.StreamExecInPod(execCtx, watch.namespace, watch.pod, provisioner.MOCOMySQLContainer, cmd, reader, io.Discard)
		_ = reader.CloseWithError(stream.err)
	}()
	err = a.followReplay(ctx, watch, stream)
	// A stream still open holds nothing once the script's outcome is known.
	giveUp()
	<-stream.done
	if err != nil {
		return fmt.Errorf("replay the shipped binlogs to %s: %w", tail.stopAt.UTC().Format(time.RFC3339), err)
	}
	return nil
}

// writeMySQLTailArchive streams the shipped files from the bucket as a tar.
func writeMySQLTailArchive(ctx context.Context, objects objectReadWriter, bucket string, files []StoredObject, writer io.Writer) error {
	archive := tar.NewWriter(writer)
	for _, object := range files {
		if object.Size <= 0 {
			return fmt.Errorf("the store reports no size for %s", object.Key)
		}
		body, err := objects.Download(ctx, bucket, object.Key)
		if err != nil {
			return fmt.Errorf("download %s: %w", object.Key, err)
		}
		name := object.Key[strings.LastIndex(object.Key, "/")+1:]
		err = archive.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: object.Size, ModTime: time.Now()})
		if err == nil {
			_, err = io.CopyN(archive, body, object.Size)
		}
		_ = body.Close()
		if err != nil {
			return fmt.Errorf("copy %s: %w", object.Key, err)
		}
	}
	return archive.Close()
}

// mysqlExecutedShell reads what the server has executed, so that a replay does
// not send it the transactions the dump holds, which it would take into memory
// only to skip (EXC-1289).
const mysqlExecutedShell = `executed=$("${client[@]}" --batch --skip-column-names -e "SELECT REPLACE(@@GLOBAL.gtid_executed, CHAR(10), '')")`

// mysqlReplayScript unpacks the archive on stdin and replays it to the point
// as MOCO's own restore replays binlogs: mysqlbinlog in UTC into mysql. File
// names were checked as binlog names when the catalog was read. $run names the run (mysqlReplayCommand): the script leaves its
// process id and, at its end, its outcome beside the directory; "ok" is written only past the replay itself.
// The script, which outlives the platform, keeps events off while it runs: they would write into the data being
// replayed, and their writes would read as the replay moving. It leaves the scheduler as it was before: as the
// platform found it when it opened the server (writeToShut), else as the script reads it.
func mysqlReplayScript(tail *mysqlTail) string {
	files := make([]string, 0, len(tail.files))
	for _, object := range tail.files {
		name := strings.TrimSuffix(object.Key[strings.LastIndex(object.Key, "/")+1:], ".gz")
		files = append(files, mysqlReplayDir+"/"+name)
	}
	return `set -euo pipefail
dir=` + mysqlReplayDir + `
ok=
events='` + tail.events + `'
echo "$run $$" > "$dir.pid"
client=(mysql --defaults-extra-file=` + provisioner.MOCOAdminDefaultsFile + `)
` + mysqlReplayEventsShell + `
` + mysqlPastEventsShell + `
rm -rf "$dir"
mkdir -p "$dir"
trap 'rm -rf "$dir"; [ -n "$ok" ] || { { past_events_gone && events_back; } || :; echo "$run failed" > "$dir.end"; }' EXIT
events_off
tar -x -C "$dir"
gunzip "$dir"/` + binlogBase + `*.gz
` + mysqlExecutedShell + `
TZ=Etc/UTC mysqlbinlog --exclude-gtids="$executed" --stop-datetime='` + tail.stopAt.UTC().Format(mysqlbinlogTimeFormat) + `' ` + strings.Join(files, " ") +
		` | "${client[@]}" --binary-mode
past_events_gone
events_back
ok=1
echo "$run ok" > "$dir.end.new"
mv "$dir.end.new" "$dir.end"
`
}

// MySQLBinlogSweep ships Kubernetes MySQL projects' binlogs between backups
// (EXC-587). Only the replica that leads ships, so two never flush at once.
type MySQLBinlogSweep struct {
	adapter   *MySQLBackupAdapter
	instances storage.InstanceStore
	leader    *Leadership
	// patience is how long a pass waits for one project before it goes on to the next.
	patience time.Duration
	alerts   *AlertingService
	notifier AlertNotifier
	now      func() time.Time
	// mu guards what turns running aside share.
	mu      sync.Mutex
	busy    map[string]bool
	started map[string]time.Time
	failing map[string]fileFailures
	tries   map[string]backupTries
	owed    map[string]bool
	checked map[string]bool
	// firstTried (by project and server) and stuckSince (by project), under mu: the first backup asked for, and since
	// when the logs could not be removed.
	firstTried map[string]time.Time
	stuckSince map[string]time.Time
	holder     DiskHolder
}

func NewMySQLBinlogSweep(adapter *MySQLBackupAdapter, instances storage.InstanceStore, leader *Leadership) *MySQLBinlogSweep {
	return &MySQLBinlogSweep{adapter: adapter, instances: instances, leader: leader,
		patience: mysqlShipPatience, now: time.Now, busy: map[string]bool{},
		started: map[string]time.Time{}, failing: map[string]fileFailures{}, tries: map[string]backupTries{}, owed: map[string]bool{}, checked: map[string]bool{},
		firstTried: map[string]time.Time{}, stuckSince: map[string]time.Time{}}
}

// Run sweeps every interval until ctx ends.
func (s *MySQLBinlogSweep) Run(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		s.Sweep(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Sweep is one pass; a project's failure is logged and the next goes on.
func (s *MySQLBinlogSweep) Sweep(ctx context.Context) {
	leading, err := s.leader.IsLeader(ctx)
	if err != nil {
		log.Printf("ERROR: mysql binlog sweep: leadership: %v", err)
		return
	}
	if !leading {
		return
	}
	projects, err := s.instances.FindAll()
	if err != nil {
		log.Printf("ERROR: mysql binlog sweep: list projects: %v", err)
		return
	}
	for _, inst := range projects {
		if kubeMySQLWithNamespace(inst) {
			s.turnOf(ctx, inst)
		}
	}
}
