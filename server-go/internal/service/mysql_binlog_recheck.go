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
	binlogMagic         = "\xfebin"
	binlogEventHeader   = 19
	binlogStopEvent     = 3
	binlogRotateEvent   = 4
	mysqlIdentitySQL    = "SELECT @@server_uuid, @@log_bin_basename;\n"
	mysqlBinlogsSQL     = "SHOW BINARY LOGS;\n"
)

// restorable is whether every file the mark counts has been confirmed whole.
func (m mysqlShipMark) restorable() bool { return m.Checked == m.NextBinlog && len(m.Unread) == 0 }

// storedRun is one run whose stored files are being checked.
type storedRun struct {
	inst    *domain.DatabaseInstance
	backup  mysqlBackup
	dir     string
	mark    mysqlShipMark
	objects mysqlObjectStore
	bucket  string
	server  *binlogServer
}

// CheckStoredBinlogs confirms up to mysqlCheckedPerPass stored files of the project's runs and says
// whether this pass had to cut one of them.
func (a *MySQLBackupAdapter) CheckStoredBinlogs(ctx context.Context, inst *domain.DatabaseInstance) (cut bool, err error) {
	if a.streamer == nil || !a.BackupsConfigured() {
		return false, nil
	}
	backups, marks, err := a.catalog(ctx, inst)
	if err != nil {
		return false, err
	}
	store, objects, err := a.openReadWriter(ctx)
	if err != nil {
		return false, err
	}
	budget := mysqlCheckedPerPass
	var failed error
	for _, backup := range completedMySQLBackups(backups) {
		mark, ok := marks[backup.ID]
		if !ok || mark.Gap || mark.restorable() {
			continue
		}
		run := &storedRun{inst: inst, backup: backup, dir: mysqlShippedPrefix(inst, backup.ID), mark: mark,
			objects: a.bounded(objects), bucket: store.Bucket}
		runCut, err := a.checkRun(ctx, run, &budget)
		cut = cut || runCut
		if err != nil {
			failed = errors.Join(failed, fmt.Errorf("check the shipped binlogs of backup %s: %w", backup.ID, err))
		}
	}
	return cut, failed
}

// checkRun retries the run's unread files, then goes on from where the last pass stopped. The mark
// is saved after each file.
func (a *MySQLBackupAdapter) checkRun(ctx context.Context, run *storedRun, budget *int) (bool, error) {
	if run.mark.Checked == "" {
		run.mark.Checked = run.mark.FirstBinlog
	}
	ahead, err := binlogRange(run.mark.Checked, run.mark.NextBinlog)
	if err != nil {
		return false, err
	}
	for _, file := range append(slices.Clone(run.mark.Unread), ahead...) {
		if *budget == 0 {
			return false, nil
		}
		*budget--
		cut, err := a.checkFile(ctx, run, file)
		if err != nil {
			return false, err
		}
		if err := writeMySQLShipMark(ctx, run.objects, run.bucket, run.dir, run.mark); err != nil {
			return false, err
		}
		if cut {
			return true, nil
		}
	}
	return false, nil
}

// checkFile moves the mark past file: confirmed, sent again, kept as unread, or cut.
func (a *MySQLBackupAdapter) checkFile(ctx context.Context, run *storedRun, file string) (cut bool, err error) {
	key := run.dir + file + ".gz"
	stored, readErr := measureStored(ctx, run.objects, run.bucket, key)
	whole := readErr == nil && stored.closed
	if !whole {
		server, err := a.serverOf(ctx, run)
		if err != nil {
			return false, err
		}
		size, held := server.sizes[file]
		switch {
		case held && readErr == nil && stored.bytes == size:
			whole = true
		case held:
			log.Printf("WARNING: mysql binlog check %s: sending %s of backup %s again", run.inst.ProjectID, file, run.backup.ID)
			err := a.shipFile(ctx, server.target, podFile{path: server.dir + "/" + file, size: size}, key)
			whole = err == nil
			readErr = err
		}
		if !held && (readErr == nil || !run.stored(file)) {
			a.cutBefore(ctx, run, file)
			return true, nil
		}
	}
	run.settle(file, whole, readErr)
	return false, nil
}

func (run *storedRun) stored(file string) bool {
	_, there := run.backup.Shipped[file]
	return there
}

// settle records file as looked at; one that could not be read or sent is tried again first.
func (run *storedRun) settle(file string, whole bool, failure error) {
	run.mark.Unread = slices.DeleteFunc(run.mark.Unread, func(name string) bool { return name == file })
	if !whole {
		log.Printf("ERROR: mysql binlog check %s: %s of backup %s cannot be checked yet: %v", run.inst.ProjectID, file, run.backup.ID, failure)
		run.mark.Unread = append(run.mark.Unread, file)
	}
	if index, err := binlogIndex(file); err == nil && run.mark.Checked <= file {
		run.mark.Checked = binlogName(index + 1)
	}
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
	run.mark.Unread = slices.DeleteFunc(run.mark.Unread, func(name string) bool { return name >= file })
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
		if run.mark.Checked > file && !slices.Contains(run.mark.Unread, file) {
			continue
		}
		stored, err := measureStored(ctx, run.objects, run.bucket, run.dir+file+".gz")
		if err != nil {
			return errors.New("part of it cannot be read")
		}
		if stored.closed {
			continue
		}
		server, err := a.serverOf(ctx, run)
		if err != nil || server.sizes[file] != stored.bytes {
			return errors.New("part of it is not complete")
		}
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
