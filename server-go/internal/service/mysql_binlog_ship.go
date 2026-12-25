package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// MOCO uploads a run's binlogs only at the next run, so without more a
// restore stops at the newest backup. Between runs the platform ships the
// binlogs of the newest run's source instance into that run's
// excalibase-binlogs/<run>/ directory (EXC-587). MOCO's restore ignores the
// directory: a restore past the newest run is MOCO's restore of that run
// followed by the platform replaying the shipped files to the point.
//
// A ship reads the time and the committed GTIDs on the primary, waits until
// the source instance has applied them, flushes it, uploads the closed files
// and records in the ship mark that every transaction committed before that
// time is shipped. An idle cluster is not flushed: only the time moves.

const (
	mysqlShippedDir   = "excalibase-binlogs"
	mysqlShipMarkFile = "shipped.json"
	// mysqlSourceCatchUp bounds the wait for the source to apply what the
	// primary committed; a replica further behind is retried next pass.
	mysqlSourceCatchUp       = 30
	mysqlExecutedSQL         = "SELECT @@global.gtid_executed;\n"
	mysqlServerSQL           = "SELECT @@server_uuid;\n"
	mocoOfflineField         = "offline"
	mocoBackupField          = "backup"
	readMySQLClusterOfFailed = "read the MySQL cluster of %s: %w"
)

// mysqlGTIDSet is what a GTID set printed by mysqld looks like (tags included).
var mysqlGTIDSet = regexp.MustCompile(`^[0-9A-Za-z_:,\-]*$`)

// mysqlBinlogDir is an absolute directory without shell metacharacters.
var mysqlBinlogDir = regexp.MustCompile(`^/[A-Za-z0-9/_.\-]+$`)

// PodStreamer runs a command in a pod's container with its input and output
// streamed; *k8s.Client is the production one.
type PodStreamer interface {
	StreamExecInPod(ctx context.Context, namespace, pod, container string, cmd []string, stdin io.Reader, stdout io.Writer) error
}

// objectReadWriter is a store the platform writes shipped binlogs to and
// reads them back from; AWSS3Uploader is one.
type objectReadWriter interface {
	Upload(ctx context.Context, bucket, key string, body io.Reader) (int64, error)
	Download(ctx context.Context, bucket, key string) (io.ReadCloser, error)
}

// mysqlShipMark is how far the binlogs shipped after a run reach: every
// transaction committed before Through is in FirstBinlog..NextBinlog-1 of
// Server, the run's backup source.
type mysqlShipMark struct {
	Run         string    `json:"run"`
	Server      string    `json:"serverUuid"`
	FirstBinlog string    `json:"firstBinlog"`
	NextBinlog  string    `json:"nextBinlog"`
	Through     time.Time `json:"through"`
	GTIDs       string    `json:"gtidExecuted"`
	// Checked is the first file not yet read back from the store (EXC-1283); a mark written
	// before files were read back has none.
	Checked string `json:"checkedTo,omitempty"`
	// Unread are files before Checked that could not be checked yet; Gap says one was not whole and
	// is gone from the server, so the run ends before NextBinlog.
	Unread []unreadFile `json:"unread,omitempty"`
	Gap    bool         `json:"gap,omitempty"`
}

// errBinlogLost is a run whose logs can no longer be saved: only a new backup goes further.
var errBinlogLost = errors.New("the change log after the last upload cannot be saved")

// mysqlBackupSource is MOCO's record of the newest run.
type mysqlBackupSource struct {
	Run    string
	Index  int64
	Server string
	Binlog string
}

// SetPodStreamer wires the exec the ship and the replay run through.
func (a *MySQLBackupAdapter) SetPodStreamer(s PodStreamer) { a.streamer = s }

// ShipBinlogs ships what the newest run's source instance closed since the
// last ship. A cluster that is offline or has no backup yet is skipped.
func (a *MySQLBackupAdapter) ShipBinlogs(ctx context.Context, inst *domain.DatabaseInstance) error {
	if a.streamer == nil {
		return errors.New("binlog shipping needs pod exec, which is not wired")
	}
	cluster, err := a.kube.GetCRD(ctx, k8s.MOCOClusterGVR, inst.Namespace, k8s.MySQLClusterName(inst.Infra))
	if err != nil {
		return fmt.Errorf(readMySQLClusterOfFailed, inst.ProjectID, err)
	}
	source, ok := mysqlBackupSourceOf(cluster)
	if !ok {
		return nil
	}
	store, objects, err := a.openReadWriter(ctx)
	if err != nil {
		return err
	}
	objects = a.bounded(objects)
	held, err := storeHoldsRun(ctx, objects, store.Bucket, inst, source.Run)
	if err != nil || !held {
		return err
	}
	state, err := a.commitStateOn(ctx, inst.Namespace, k8s.MySQLPrimaryPod(cluster))
	if err != nil {
		return err
	}
	current := mysqlShipRun{source: source, pod: k8s.MySQLPodName(inst.Infra, source.Index), dir: mysqlShippedPrefix(inst, source.Run)}
	replicas, _, _ := unstructured.NestedInt64(cluster.Object, "spec", mocoReplicasField)
	current.gone = source.Index >= max(replicas, 1)
	if err := a.shipRun(ctx, inst.Namespace, store.Bucket, objects, current, state); err != nil {
		return err
	}
	tail, err := a.openTail(ctx, inst, cluster, source, store.Bucket, objects)
	if err != nil || tail == nil {
		return err
	}
	err = a.shipRun(ctx, inst.Namespace, store.Bucket, objects, *tail, state)
	if errors.Is(err, errBinlogLost) {
		// A newer backup exists already, so this loss asks for none.
		return fmt.Errorf("upload the logs before backup %s: %v", source.Run, err)
	}
	return err
}

// mysqlShipRun is one run's uploads: the server they come from and where they go.
type mysqlShipRun struct {
	source mysqlBackupSource
	pod    string
	dir    string
	// gone is that the instance was removed with the copies.
	gone bool
}

// shipRun uploads what the run's server has closed and moves the run's mark to state.
func (a *MySQLBackupAdapter) shipRun(ctx context.Context, namespace, bucket string, objects mysqlObjectStore,
	run mysqlShipRun, state hostMySQLCommitState) error {
	mark, err := a.shipMarkOf(ctx, objects, bucket, run.dir)
	if err != nil {
		return err
	}
	if mark != nil && mark.Gap {
		return fmt.Errorf("%w: the run ends before a file that was not whole", errBinlogLost)
	}
	// An idle cluster is not flushed: only the time moves.
	if mark != nil && mark.GTIDs == state.GTIDs {
		mark.Through = state.At
		return writeMySQLShipMark(ctx, objects, bucket, run.dir, *mark)
	}
	// Writes are waiting, and the instance they are read from was removed with the copies.
	if run.gone {
		return fmt.Errorf("%w: the instance backup %s was taken from is gone", errBinlogLost, run.source.Run)
	}
	target := mysqlShipTarget{namespace: namespace, pod: run.pod, objects: objects, bucket: bucket, dir: run.dir}
	next, err := a.flushSource(ctx, target.namespace, target.pod, run.source, state.GTIDs)
	if err != nil {
		return err
	}
	return a.shipClosed(ctx, target, run.source, next, state, shipProgress(mark, run.source, state))
}

// shipProgress is the mark as it stands before this pass: what the earlier ones counted.
func shipProgress(mark *mysqlShipMark, source mysqlBackupSource, state hostMySQLCommitState) mysqlShipMark {
	if mark != nil {
		return *mark
	}
	at, err := time.Parse(k8s.MOCOBackupTimeFormat, source.Run)
	if err != nil {
		at = state.At
	}
	return mysqlShipMark{Run: source.Run, Server: source.Server, FirstBinlog: source.Binlog,
		NextBinlog: source.Binlog, Through: at, Checked: source.Binlog}
}

// openTail is the run before source's whose uploads stop short of source's backup, while the server
// they came from still runs; nil when there is none. MOCO cannot save the logs the platform has
// removed, so only the platform's uploads cover that stretch.
func (a *MySQLBackupAdapter) openTail(ctx context.Context, inst *domain.DatabaseInstance, cluster *unstructured.Unstructured,
	source mysqlBackupSource, bucket string, objects mysqlObjectStore) (*mysqlShipRun, error) {
	runAt, err := time.Parse(k8s.MOCOBackupTimeFormat, source.Run)
	if err != nil {
		return nil, err
	}
	backups, err := a.backups(ctx, inst)
	if err != nil {
		return nil, err
	}
	var previous mysqlBackup
	for _, backup := range completedMySQLBackups(backups) {
		if backup.At.Before(runAt) {
			previous = backup
		}
	}
	if previous.ShipMark == "" || previous.Binlog {
		return nil, nil
	}
	mark, err := readMySQLShipMark(ctx, objects, bucket, previous.ShipMark)
	if err != nil || mark.Gap || !mark.Through.Before(runAt) {
		return nil, err
	}
	replicas, _, _ := unstructured.NestedInt64(cluster.Object, "spec", mocoReplicasField)
	for index := range max(replicas, 1) {
		pod := k8s.MySQLPodName(inst.Infra, index)
		out, err := a.mysqlBatch(ctx, inst.Namespace, pod, mysqlServerSQL)
		if err != nil {
			return nil, fmt.Errorf("find the server backup %s uploads from: %w", previous.ID, err)
		}
		if strings.TrimSpace(out) == mark.Server {
			return &mysqlShipRun{
				source: mysqlBackupSource{Run: previous.ID, Index: index, Server: mark.Server, Binlog: mark.FirstBinlog},
				pod:    pod, dir: mysqlShippedPrefix(inst, previous.ID),
			}, nil
		}
	}
	return nil, nil
}

// mysqlBackupSourceOf reads status.backup; an offline cluster or one never
// backed up has nothing to ship.
func mysqlBackupSourceOf(cluster *unstructured.Unstructured) (mysqlBackupSource, bool) {
	if offline, _, _ := unstructured.NestedBool(cluster.Object, "spec", mocoOfflineField); offline {
		return mysqlBackupSource{}, false
	}
	raw, _, _ := unstructured.NestedString(cluster.Object, "status", "backup", "time")
	when, err := time.Parse(time.RFC3339, raw)
	if err != nil || when.IsZero() {
		return mysqlBackupSource{}, false
	}
	index, _, _ := unstructured.NestedInt64(cluster.Object, "status", "backup", "sourceIndex")
	server, _, _ := unstructured.NestedString(cluster.Object, "status", "backup", "sourceUUID")
	binlog, _, _ := unstructured.NestedString(cluster.Object, "status", "backup", "binlogFilename")
	if _, err := binlogIndex(binlog); err != nil || len(server) != hostMySQLServerIDLength {
		return mysqlBackupSource{}, false
	}
	return mysqlBackupSource{Run: when.UTC().Format(k8s.MOCOBackupTimeFormat), Index: index, Server: server, Binlog: binlog}, true
}

func mysqlShippedPrefix(inst *domain.DatabaseInstance, run string) string {
	return k8s.MOCOBackupPrefix(inst.Namespace, inst.Infra) + mysqlShippedDir + "/" + run + "/"
}

// storeHoldsRun is whether the run's dump is in this store. After a store
// switch the cluster still names its last run, which stayed in the old one;
// binlogs shipped for it could never be restored.
func storeHoldsRun(ctx context.Context, objects ObjectDeleter, bucket string, inst *domain.DatabaseInstance, run string) (bool, error) {
	dump := k8s.MOCOBackupPrefix(inst.Namespace, inst.Infra) + run + "/" + k8s.MOCODumpFile
	keys, _, err := objects.ListKeys(ctx, bucket, dump, "", 1)
	if err != nil {
		return false, fmt.Errorf("look for backup %s: %w", run, err)
	}
	return len(keys) > 0, nil
}

func (a *MySQLBackupAdapter) openReadWriter(ctx context.Context) (*domain.S3Credentials, mysqlObjectStore, error) {
	store, objects, err := a.openBucket(ctx)
	if err != nil {
		return nil, nil, err
	}
	readWriter, ok := objects.(mysqlObjectStore)
	if !ok {
		return nil, nil, errors.New("the backup store cannot write shipped binlogs")
	}
	return store, readWriter, nil
}

// mysqlObjectStore lists, writes and reads the bucket.
type mysqlObjectStore interface {
	ObjectDeleter
	objectReadWriter
}

// shipMarkOf is the ship mark under dir, nil before the first.
func (a *MySQLBackupAdapter) shipMarkOf(ctx context.Context, objects mysqlObjectStore, bucket, dir string) (*mysqlShipMark, error) {
	keys, _, err := objects.ListKeys(ctx, bucket, dir+mysqlShipMarkFile, "", 1)
	if err != nil {
		return nil, fmt.Errorf("look for the ship mark: %w", err)
	}
	if len(keys) == 0 {
		return nil, nil
	}
	mark, err := readMySQLShipMark(ctx, objects, bucket, keys[0])
	if err != nil {
		return nil, err
	}
	return &mark, nil
}

// commitStateOn reads the server, its UTC clock and what it committed.
func (a *MySQLBackupAdapter) commitStateOn(ctx context.Context, namespace, pod string) (hostMySQLCommitState, error) {
	out, err := a.mysqlBatch(ctx, namespace, pod, hostMySQLCommitStateSQL)
	if err != nil {
		return hostMySQLCommitState{}, fmt.Errorf("read the committed transactions on %s: %w", pod, err)
	}
	state, err := parseMySQLCommitState(out)
	if err != nil {
		return hostMySQLCommitState{}, err
	}
	if !mysqlGTIDSet.MatchString(state.GTIDs) {
		return hostMySQLCommitState{}, fmt.Errorf("unexpected GTID set %q", state.GTIDs)
	}
	return state, nil
}

// mysqlShipTarget is the source pod files are read from and where they go.
type mysqlShipTarget struct {
	namespace string
	pod       string
	objects   mysqlObjectStore
	bucket    string
	dir       string
}

// flushedSource is the source after its flush: where its binlogs are and
// the file the flush opened.
type flushedSource struct {
	dir  string
	file string
}

// flushSource waits until the source has applied gtids, then closes its
// binlog. The source must still be the server MOCO backed up.
func (a *MySQLBackupAdapter) flushSource(ctx context.Context, namespace, pod string, source mysqlBackupSource, gtids string) (flushedSource, error) {
	out, err := a.mysqlBatch(ctx, namespace, pod,
		fmt.Sprintf("SELECT @@server_uuid, WAIT_FOR_EXECUTED_GTID_SET('%s', %d);\n", gtids, mysqlSourceCatchUp))
	if err != nil {
		return flushedSource{}, fmt.Errorf("wait for %s to apply the committed transactions: %w", pod, err)
	}
	fields := strings.Fields(out)
	switch {
	case len(fields) != 2:
		return flushedSource{}, fmt.Errorf("unexpected answer from %s: %q", pod, strings.TrimSpace(out))
	case fields[0] != source.Server:
		return flushedSource{}, fmt.Errorf("%w: %s is no longer the server backup %s was taken from", errBinlogLost, pod, source.Run)
	case fields[1] != "0":
		return flushedSource{}, fmt.Errorf("%s did not apply the committed transactions within %ds", pod, mysqlSourceCatchUp)
	}
	out, err = a.mysqlBatch(ctx, namespace, pod, "FLUSH BINARY LOGS;\n"+
		"SELECT @@log_bin_basename, JSON_UNQUOTE(JSON_EXTRACT(LOCAL, '$.binary_log_file')) FROM performance_schema.log_status;\n")
	if err != nil {
		return flushedSource{}, fmt.Errorf("flush the binlogs on %s: %w", pod, err)
	}
	fields = strings.Fields(out)
	if len(fields) != 2 || !mysqlBinlogDir.MatchString(fields[0]) {
		return flushedSource{}, fmt.Errorf("unexpected binlog state on %s: %q", pod, strings.TrimSpace(out))
	}
	if _, err := binlogIndex(fields[1]); err != nil {
		return flushedSource{}, err
	}
	return flushedSource{dir: path.Dir(fields[0]), file: fields[1]}, nil
}

// shipClosed uploads the source's files from the first one mark does not count up to the one the
// flush opened. The mark moves file by file, so a failure loses none of what was read back.
func (a *MySQLBackupAdapter) shipClosed(ctx context.Context, target mysqlShipTarget, source mysqlBackupSource, flushed flushedSource,
	state hostMySQLCommitState, mark mysqlShipMark) error {
	out, err := a.mysqlBatch(ctx, target.namespace, target.pod, mysqlBinlogsSQL)
	if err != nil {
		return fmt.Errorf("list the binlogs on %s: %w", target.pod, err)
	}
	sizes := binlogSizes(out)
	files, err := binlogRange(mark.NextBinlog, flushed.file)
	if err != nil {
		return err
	}
	allChecked := mark.Checked == mark.NextBinlog
	for _, file := range files {
		size, present := sizes[file]
		if !present {
			if !a.missingTwice(target.dir + file) {
				return fmt.Errorf("%s does not list %s; looking again on the next pass", target.pod, file)
			}
			return fmt.Errorf("%w: %s no longer holds %s", errBinlogLost, target.pod, file)
		}
		a.absent.Delete(target.dir + file)
		if err := a.shipFile(ctx, target, podFile{path: flushed.dir + "/" + file, size: size}, target.dir+file+".gz"); err != nil {
			return &unshippedFile{file: file, err: err}
		}
		index, err := binlogIndex(file)
		if err != nil {
			return err
		}
		mark.NextBinlog = binlogName(index + 1)
		if allChecked {
			mark.Checked = mark.NextBinlog
		}
		if err := writeMySQLShipMark(ctx, target.objects, target.bucket, target.dir, mark); err != nil {
			return err
		}
	}
	// Only with every file in does the mark reach the moment the commit state was read.
	mark.NextBinlog, mark.Through, mark.GTIDs = flushed.file, state.At, state.GTIDs
	if allChecked {
		mark.Checked = flushed.file
	}
	return writeMySQLShipMark(ctx, target.objects, target.bucket, target.dir, mark)
}

// mysqlBatch runs statements on a pod's mysqld as MOCO's admin over the socket.
func (a *MySQLBackupAdapter) mysqlBatch(ctx context.Context, namespace, pod, statements string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, mysqlStatementLimit)
	defer cancel()
	var out bytes.Buffer
	cmd := []string{"mysql", "--defaults-extra-file=" + provisioner.MOCOAdminDefaultsFile, "--batch", "--skip-column-names"}
	if err := a.streamer.StreamExecInPod(ctx, namespace, pod, provisioner.MOCOMySQLContainer, cmd, strings.NewReader(statements+mysqlEndSQL), &out); err != nil {
		return "", err
	}
	return wholeAnswer(out.String())
}

func readMySQLShipMark(ctx context.Context, objects objectReadWriter, bucket, key string) (mysqlShipMark, error) {
	body, err := objects.Download(ctx, bucket, key)
	if err != nil {
		return mysqlShipMark{}, fmt.Errorf("read ship mark %s: %w", key, err)
	}
	defer body.Close()
	var mark mysqlShipMark
	if err := json.NewDecoder(io.LimitReader(body, 1<<16)).Decode(&mark); err != nil {
		return mysqlShipMark{}, fmt.Errorf("read ship mark %s: %w", key, err)
	}
	if _, err := binlogRange(mark.FirstBinlog, mark.NextBinlog); err != nil || mark.Through.IsZero() {
		return mysqlShipMark{}, fmt.Errorf("ship mark %s is incomplete", key)
	}
	return mark, nil
}

func writeMySQLShipMark(ctx context.Context, objects objectReadWriter, bucket, dir string, mark mysqlShipMark) error {
	body, err := json.Marshal(mark)
	if err != nil {
		return err
	}
	if _, err := objects.Upload(ctx, bucket, dir+mysqlShipMarkFile, bytes.NewReader(body)); err != nil {
		return fmt.Errorf("write the ship mark of run %s: %w", mark.Run, err)
	}
	return nil
}
