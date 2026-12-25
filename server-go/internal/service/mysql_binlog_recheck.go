package service

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"path"
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// Files stored before uploads were read back are checked here, a few per pass and apart from the
// shipping, and before any restore that would replay one (EXC-1283). A file that ends with the event
// a server closes a binlog with is whole. Any other is compared with the server's size, and once the
// server no longer has it, nothing from it on is offered.

const (
	mysqlCheckedPerPass = 8
	// mysqlRetriesPerPass is how many of those places files that failed before may take.
	mysqlRetriesPerPass = 2
	// mysqlGiveUpAfter is the tries after which a file that cannot be read is given up.
	mysqlGiveUpAfter  = 3
	binlogMagic       = "\xfebin"
	binlogEventHeader = 19
	binlogStopEvent   = 3
	binlogRotateEvent = 4
	mysqlIdentitySQL  = "SELECT @@server_uuid, @@log_bin_basename;\n"
	mysqlBinlogsSQL   = "SHOW BINARY LOGS;\n"
)

// restorable is whether every file the mark counts has been confirmed whole.
func (m mysqlShipMark) restorable() bool { return m.Checked == m.NextBinlog && len(m.Unread) == 0 }

func (m mysqlShipMark) unread(file string) int {
	return slices.IndexFunc(m.Unread, func(u unreadFile) bool { return u.Name == file })
}

// mysqlCheckWaits are how long after its first and later failures a file is tried again.
var mysqlCheckWaits = []time.Duration{15 * time.Minute, 2 * time.Hour}

// unreadFile is a file that could not be checked, the tries it has had and when the next is due.
type unreadFile struct {
	Name  string    `json:"name"`
	Tries int       `json:"tries"`
	Next  time.Time `json:"next"`
}

// checkReport is what a pass found: Lost says staff must hear of a file given up or cut, Pending
// that files are still to be checked.
type checkReport struct {
	Lost, Pending bool
}

// checkPlaces are the files a pass may still read.
type checkPlaces struct{ all, retries int }

// storedRun is one run whose stored files are being checked.
type storedRun struct {
	inst    *domain.DatabaseInstance
	backup  mysqlBackup
	dir     string
	mark    mysqlShipMark
	objects mysqlObjectStore
	bucket  string
	server  *binlogServer
	// lost says staff must hear of this run.
	lost bool
}

// CheckStoredBinlogs confirms up to mysqlCheckedPerPass stored files of the project's runs, the
// newest run first.
func (a *MySQLBackupAdapter) CheckStoredBinlogs(ctx context.Context, inst *domain.DatabaseInstance) (checkReport, error) {
	var report checkReport
	if a.streamer == nil || !a.BackupsConfigured() {
		report.Pending = true
		return report, nil
	}
	backups, marks, err := a.catalog(ctx, inst)
	if err != nil {
		return report, err
	}
	store, objects, err := a.openReadWriter(ctx)
	if err != nil {
		return report, err
	}
	places := checkPlaces{all: mysqlCheckedPerPass, retries: mysqlRetriesPerPass}
	var failed error
	completed := completedMySQLBackups(backups)
	for _, backup := range slices.Backward(completed) {
		mark, ok := marks[backup.ID]
		if !ok || mark.Gap || mark.restorable() {
			continue
		}
		run := &storedRun{inst: inst, backup: backup, dir: mysqlShippedPrefix(inst, backup.ID), mark: mark,
			objects: a.bounded(objects), bucket: store.Bucket}
		if err := a.checkRun(ctx, run, &places); err != nil {
			failed = errors.Join(failed, fmt.Errorf("check the shipped binlogs of backup %s: %w", backup.ID, err))
		}
		report.Lost = report.Lost || run.lost
		report.Pending = report.Pending || (!run.mark.Gap && !run.mark.restorable())
	}
	return report, failed
}

// checkRun retries the run's due files, then goes on from where the last pass stopped. The mark is
// saved after each file.
func (a *MySQLBackupAdapter) checkRun(ctx context.Context, run *storedRun, places *checkPlaces) error {
	if run.mark.Checked == "" {
		run.mark.Checked = run.mark.FirstBinlog
	}
	ahead, err := binlogRange(run.mark.Checked, run.mark.NextBinlog)
	if err != nil {
		return err
	}
	var files []string
	for _, unread := range run.mark.Unread {
		if places.retries > 0 && places.all > 0 && !a.now().Before(unread.Next) {
			places.retries, places.all = places.retries-1, places.all-1
			files = append(files, unread.Name)
		}
	}
	forward := ahead[:min(len(ahead), places.all)]
	places.all -= len(forward)
	for _, file := range append(files, forward...) {
		if err := a.checkFile(ctx, run, file); err != nil {
			return err
		}
		if err := writeMySQLShipMark(ctx, run.objects, run.bucket, run.dir, run.mark); err != nil {
			return err
		}
		if run.mark.Gap {
			return nil
		}
	}
	return nil
}

// checkFile moves the mark past file: confirmed, sent again, kept as unread, or cut.
func (a *MySQLBackupAdapter) checkFile(ctx context.Context, run *storedRun, file string) error {
	key := run.dir + file + ".gz"
	stored, readErr := measureStored(ctx, run.objects, run.bucket, key)
	if readErr == nil && stored.closed {
		run.settle(file)
		return nil
	}
	server, err := a.serverOf(ctx, run)
	if err != nil {
		if readErr == nil {
			return err
		}
		a.failedCheck(ctx, run, file, readErr, false)
		return nil
	}
	size, held := server.sizes[file]
	// A file listed again starts over: the two lists that miss it follow each other.
	if held {
		a.absent.Delete(key)
	}
	switch {
	case held && readErr == nil && stored.bytes == size:
		run.settle(file)
	case held:
		log.Printf("WARNING: mysql binlog check %s: sending %s of backup %s again", run.inst.ProjectID, file, run.backup.ID)
		if err := a.shipFile(ctx, server.target, podFile{path: server.dir + "/" + file, size: size}, key); err != nil {
			a.failedCheck(ctx, run, file, err, false)
			return nil
		}
		run.settle(file)
	case readErr == nil || !run.stored(file):
		// One list without the file is not enough to give up what follows it.
		if !a.missingTwice(key) {
			return fmt.Errorf("%s is not on the database; looking again on the next pass before its range is given up", file)
		}
		a.cutBefore(ctx, run, file)
	default:
		// Gone only counts once an earlier list missed it too.
		a.failedCheck(ctx, run, file, readErr, a.missingTwice(key))
	}
	return nil
}

func (run *storedRun) stored(file string) bool {
	_, there := run.backup.Shipped[file]
	return there
}

// pass moves the frontier past file.
func (run *storedRun) pass(file string) {
	if index, err := binlogIndex(file); err == nil && run.mark.Checked <= file {
		run.mark.Checked = binlogName(index + 1)
	}
}

// settle records file as confirmed whole.
func (run *storedRun) settle(file string) {
	run.mark.Unread = slices.DeleteFunc(run.mark.Unread, func(u unreadFile) bool { return u.Name == file })
	run.pass(file)
}

// failedCheck records a file that could not be checked. After mysqlGiveUpAfter tries staff are
// told, and if the server is known to no longer have it, its range is given up.
func (a *MySQLBackupAdapter) failedCheck(ctx context.Context, run *storedRun, file string, failure error, gone bool) {
	unread := unreadFile{Name: file}
	if at := run.mark.unread(file); at >= 0 {
		unread = run.mark.Unread[at]
		run.mark.Unread = slices.Delete(run.mark.Unread, at, at+1)
	}
	unread.Tries++
	unread.Next = a.now().Add(mysqlCheckWaits[min(unread.Tries, len(mysqlCheckWaits))-1])
	log.Printf("ERROR: mysql binlog check %s: %s of backup %s cannot be checked (try %d): %v",
		run.inst.ProjectID, file, run.backup.ID, unread.Tries, failure)
	run.lost = run.lost || unread.Tries == mysqlGiveUpAfter
	if gone && unread.Tries >= mysqlGiveUpAfter {
		run.lost = true
		a.cutBefore(ctx, run, file)
		return
	}
	run.mark.Unread = append(run.mark.Unread, unread)
	run.pass(file)
}

// cutBefore ends the mark before file: the last whole, closed file before it says how far the run
// still reaches.
func (a *MySQLBackupAdapter) cutBefore(ctx context.Context, run *storedRun, file string) {
	reaches := run.backup.At
	index, _ := binlogIndex(file)
	first, _ := binlogIndex(run.mark.FirstBinlog)
	for previous := index - 1; previous >= first; previous-- {
		stored, err := measureStored(ctx, run.objects, run.bucket, run.dir+binlogName(previous)+".gz")
		if err == nil && stored.closed {
			// Everything committed before the second the file was closed in is in it or before it.
			if before := stored.closedAt.Add(-time.Second); before.After(reaches) {
				reaches = before
			}
			break
		}
	}
	log.Printf("ERROR: mysql binlog check %s: %s of backup %s is not whole and no longer on the database; its change log after %s cannot be used",
		run.inst.ProjectID, file, run.backup.ID, reaches.Format(time.RFC3339))
	run.mark.NextBinlog, run.mark.Checked, run.mark.Through, run.mark.Gap = file, file, reaches, true
	run.lost = true
	run.mark.Unread = slices.DeleteFunc(run.mark.Unread, func(u unreadFile) bool { return u.Name >= file })
}

// binlogServer is the instance a mark's files came from; its sizes are empty when it is gone.
type binlogServer struct {
	target mysqlShipTarget
	dir    string
	sizes  map[string]int64
}

// serverOf finds the instance the run's files came from. That it is gone is only said when there is
// no cluster or every instance answered: a server that cannot be asked must not cost a restore window.
func (a *MySQLBackupAdapter) serverOf(ctx context.Context, run *storedRun) (*binlogServer, error) {
	if run.server != nil {
		return run.server, nil
	}
	inst := run.inst
	cluster, err := a.kube.GetCRD(ctx, k8s.MOCOClusterGVR, inst.Namespace, k8s.MySQLClusterName(inst.Infra))
	if apierrors.IsNotFound(err) {
		run.server = &binlogServer{}
		return run.server, nil
	}
	if err != nil {
		return nil, fmt.Errorf(readClusterFailed, err)
	}
	if offline, _, _ := unstructured.NestedBool(cluster.Object, "spec", "offline"); offline {
		return nil, errors.New("the database is stopped, so its files cannot be compared yet")
	}
	replicas, _, _ := unstructured.NestedInt64(cluster.Object, "spec", mocoReplicasField)
	for index := range max(replicas, 1) {
		pod := k8s.MySQLPodName(inst.Infra, index)
		out, err := a.mysqlBatch(ctx, inst.Namespace, pod, mysqlIdentitySQL)
		if err != nil {
			return nil, fmt.Errorf("ask %s which server it is: %w", pod, err)
		}
		fields := strings.Fields(out)
		if len(fields) != 2 || !mysqlBinlogDir.MatchString(fields[1]) {
			return nil, fmt.Errorf("unexpected identity of %s: %q", pod, strings.TrimSpace(out))
		}
		if fields[0] != run.mark.Server {
			continue
		}
		listed, err := a.mysqlBatch(ctx, inst.Namespace, pod, mysqlBinlogsSQL)
		if err != nil {
			return nil, fmt.Errorf("list the binlogs on %s: %w", pod, err)
		}
		run.server = &binlogServer{target: mysqlShipTarget{namespace: inst.Namespace, pod: pod, objects: run.objects, bucket: run.bucket},
			dir: path.Dir(fields[1]), sizes: binlogSizes(listed)}
		return run.server, nil
	}
	run.server = &binlogServer{}
	return run.server, nil
}

// restoreAt is mysqlRestoreAt for a restore about to run: a range nobody has checked is checked
// now, before anything is created or replaced.
func (a *MySQLBackupAdapter) restoreAt(ctx context.Context, inst *domain.DatabaseInstance, backups []mysqlBackup,
	marks map[string]mysqlShipMark, wanted time.Time) (time.Time, *mysqlTail, error) {
	point, tail, err := mysqlRestoreAt(backups, marks, wanted)
	if err != nil || tail == nil {
		return point, tail, err
	}
	for _, backup := range completedMySQLBackups(backups) {
		mark := marks[backup.ID]
		if !backup.At.Equal(point) || mark.restorable() {
			continue
		}
		store, objects, err := a.openReadWriter(ctx)
		if err != nil {
			return time.Time{}, nil, err
		}
		run := &storedRun{inst: inst, backup: backup, dir: mysqlShippedPrefix(inst, backup.ID), mark: mark,
			objects: a.bounded(objects), bucket: store.Bucket}
		if err := a.verifyForRestore(ctx, run); err != nil {
			return time.Time{}, nil, &RestoreTargetError{fmt.Sprintf("the change log after %s cannot be used now (%v); restore to a backup time, or try again later",
				backup.At.UTC().Format(time.RFC3339), err)}
		}
	}
	return point, tail, nil
}

// verifyForRestore confirms every file a restore would replay, changing nothing.
func (a *MySQLBackupAdapter) verifyForRestore(ctx context.Context, run *storedRun) error {
	files, err := binlogRange(run.mark.FirstBinlog, run.mark.NextBinlog)
	if err != nil {
		return err
	}
	for _, file := range files {
		checked := run.dir + file
		if _, done := a.verified.Load(checked); done || (run.mark.Checked > file && run.mark.unread(file) < 0) {
			continue
		}
		stored, err := measureStored(ctx, run.objects, run.bucket, run.dir+file+".gz")
		if err != nil {
			return errors.New("part of it cannot be read")
		}
		if stored.closed {
			a.verified.Store(checked, true)
			continue
		}
		server, err := a.serverOf(ctx, run)
		if err != nil || server.sizes[file] != stored.bytes {
			return errors.New("part of it is not complete")
		}
		a.verified.Store(checked, true)
	}
	return nil
}

// storedBinlog is what the store holds of a shipped file: its size uncompressed, and whether it
// ends with a closing event, written at closedAt.
type storedBinlog struct {
	bytes    int64
	closed   bool
	closedAt time.Time
}

func measureStored(ctx context.Context, objects objectReadWriter, bucket, key string) (storedBinlog, error) {
	body, err := objects.Download(ctx, bucket, key)
	if err != nil {
		return storedBinlog{}, fmt.Errorf(readBackFailed, key, err)
	}
	defer body.Close()
	unpacked, err := gzip.NewReader(body)
	if err != nil {
		return storedBinlog{}, fmt.Errorf(readBackFailed, key, err)
	}
	counted := &byteCounter{w: io.Discard}
	events := bufio.NewReader(io.TeeReader(unpacked, counted))
	stored := walkBinlog(events)
	if _, err := io.Copy(io.Discard, events); err != nil {
		return storedBinlog{}, fmt.Errorf(readBackFailed, key, err)
	}
	stored.bytes = counted.n
	return stored, nil
}

// walkBinlog is closed only when the events fill the file exactly and the last one closes it.
func walkBinlog(events *bufio.Reader) storedBinlog {
	magic := make([]byte, len(binlogMagic))
	if _, err := io.ReadFull(events, magic); err != nil || string(magic) != binlogMagic {
		return storedBinlog{}
	}
	var last storedBinlog
	header := make([]byte, binlogEventHeader)
	for {
		if _, err := io.ReadFull(events, header); err != nil {
			if errors.Is(err, io.EOF) {
				return last
			}
			return storedBinlog{}
		}
		size := int64(binary.LittleEndian.Uint32(header[9:13]))
		if size < binlogEventHeader {
			return storedBinlog{}
		}
		if _, err := io.CopyN(io.Discard, events, size-binlogEventHeader); err != nil {
			return storedBinlog{}
		}
		last = storedBinlog{closed: header[4] == binlogRotateEvent || header[4] == binlogStopEvent,
			closedAt: time.Unix(int64(binary.LittleEndian.Uint32(header[:4])), 0).UTC()}
	}
}
