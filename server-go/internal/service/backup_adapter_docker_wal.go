package service

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/dbscript"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// walArchivePath is where archive_command drops closed WAL segments inside
// the project's container (provisioner.EnableWALArchive).
const walArchivePath = provisioner.WALArchiveDir

const pgDataPath = "/var/lib/postgresql/data"

// walArchiveTarScript archives the WAL archive, without the files archive_command is still copying. The
// engine proxy of a single host takes `bash -c <script>` and no further arguments.
const walArchiveTarScript = `set -euo pipefail
cd ` + walArchivePath + `
find . -maxdepth 1 -type f ! -name '*.part' -print0 | tar --null --no-recursion -cf - -T -`

// walFileName matches what archive_command leaves: a segment, a timeline
// history, or a backup history file. Anything else in the directory (a
// segment still being copied, or a file the tenant put there) is left alone.
var walFileName = regexp.MustCompile(`^([0-9A-F]{24}|[0-9A-F]{8}\.history|[0-9A-F]{24}\.[0-9A-F]{8}\.backup)$`)

// ErrNoWALArchive is a project with backups whose container has nowhere
// archive_command writes: nothing it writes reaches its backups.
var ErrNoWALArchive = errors.New("the project's database has no WAL archive")

// ErrNoStreamer is an adapter wired without a way to read a container's files.
var ErrNoStreamer = errors.New("container streamer not configured")

// SetStreamer is how the adapter reads files out of a project's container.
func (a *DockerBackupAdapter) SetStreamer(streamer ContainerStreamer) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.streamer = streamer
}

// ErrWALNotArchived is a closed segment the database did not put in its archive in time: what it holds is in the
// container only, and in no backup store.
var ErrWALNotArchived = errors.New("the database has not archived its latest WAL")

// errWALNotSwitched is a database that did not close a segment: stopped, still recovering, or not answering.
var errWALNotSwitched = fmt.Errorf("%w: it did not close its WAL segment", ErrWALNotArchived)

// walArchivedLimit is how long a closed segment is waited for, and walQuestionLimit one answer about it: a frozen
// database gives none.
const (
	walArchivedPoll  = 200 * time.Millisecond
	walArchivedLimit = 2 * time.Minute
	walQuestionLimit = 10 * time.Second
)

// archiveStuckAfter is how old the oldest waiting segment is when a silent archiver counts as stuck.
const archiveStuckAfter = 5 * time.Minute

// The segment of the byte before where the switch left off: with nothing written since the last one, that position
// is the boundary itself, and its own name is the next, still empty segment.
const switchWALSQL = "SELECT pg_walfile_name(pg_switch_wal() - 1);\n"

// walPendingSQL counts what is not archived up to a segment, or says that nothing ever will be. A segment counts
// as archived by its .done file, or once Postgres has removed it, which it does only to an archived one: a missing
// .ready file is also what a status file Postgres could not write looks like. Segments older than the first .done
// one were written before archiving was turned on. The status files outlive what a crash does to pg_stat_archiver.
const walPendingSQL = `WITH status AS (SELECT name FROM pg_ls_archive_statusdir()),
done AS (SELECT left(name, 24) COLLATE "C" AS segment FROM status WHERE name ~ '^[0-9A-F]{24}[.]done$')
SELECT CASE WHEN current_setting('archive_mode') = 'off' THEN 'off' ELSE (
  SELECT count(*) FROM (
    SELECT name FROM status WHERE name LIKE '%%.ready' AND left(name, 24) COLLATE "C" <= '%[1]s'
    UNION ALL
    SELECT w.name FROM pg_ls_waldir() w
    WHERE w.name ~ '^[0-9A-F]{24}$' AND left(w.name, 8) = left('%[1]s', 8) AND w.name COLLATE "C" <= '%[1]s'
      AND w.name COLLATE "C" NOT IN (SELECT segment FROM done)
      AND (w.name = '%[1]s' OR w.name COLLATE "C" >
        (SELECT min(segment) FROM done WHERE left(segment, 8) = left('%[1]s', 8)))
  ) AS pending)::text END;
`

// errArchiveModeOff is a database that archives nothing.
var errArchiveModeOff = errors.New("archive_mode is off")

// archiverFailingSQL says whether the database cannot archive: the archiver never runs, the last thing it did was
// fail, or, for a command that hangs and so fails nothing, a segment has waited long with none archived since.
const archiverFailingSQL = `SELECT current_setting('archive_mode') = 'off'
  OR coalesce(last_failed_time > coalesce(last_archived_time, '-infinity'), false)
  OR (coalesce(last_archived_time < now() - interval '%[1]d milliseconds', true)
      AND EXISTS (SELECT 1 FROM pg_ls_archive_statusdir()
        WHERE name LIKE '%%.ready' AND modification < now() - interval '%[1]d milliseconds'))
FROM pg_stat_archiver;
`

// errCannotArchive is a database whose closed segments stay where they are.
var errCannotArchive = errors.New("the database cannot archive its WAL")

// errShippingBusy is a project whose WAL another pass, or a restore, holds.
var errShippingBusy = errors.New("the project's WAL is being handled already")

func (a *DockerBackupAdapter) shippingLock(projectID string) *sync.Mutex {
	lock, _ := a.shipping.LoadOrStore(projectID, &sync.Mutex{})
	return lock.(*sync.Mutex)
}

// ShipWAL moves the project's closed WAL segments into the backup store and
// removes them from its container (EXC-593). It does not wait for a project
// that is held, so that one slow removal holds up no other project's WAL.
func (a *DockerBackupAdapter) ShipWAL(ctx context.Context, inst *domain.DatabaseInstance) error {
	lock := a.shippingLock(inst.ProjectID)
	if !lock.TryLock() {
		return errShippingBusy
	}
	defer lock.Unlock()
	return a.shipHeld(ctx, inst)
}

// RefreshWALArchive closes the current segment and ships it with the rest, once the database has archived it.
// What is archived is shipped even when the latest segment is not.
func (a *DockerBackupAdapter) RefreshWALArchive(ctx context.Context, inst *domain.DatabaseInstance) error {
	lock := a.shippingLock(inst.ProjectID)
	lock.Lock()
	defer lock.Unlock()
	closeErr := a.closeWAL(ctx, inst)
	return errors.Join(a.shipHeld(ctx, inst), closeErr)
}

// shipHeld ships what is archived, with the project's shipping lock already held.
func (a *DockerBackupAdapter) shipHeld(ctx context.Context, inst *domain.DatabaseInstance) error {
	dc, err := a.dockerClient()
	if err != nil {
		return err
	}
	if inst.Namespace == "" {
		return fmt.Errorf("no container id on instance")
	}
	shipped, err := a.uploadArchived(ctx, dc, inst)
	if len(shipped) > 0 {
		if clearErr := clearShipped(ctx, dc, inst.Namespace, shipped); clearErr != nil {
			err = errors.Join(err, clearErr)
		}
	}
	return err
}

// askDatabase runs a script in the project's database.
func askDatabase(ctx context.Context, dc provisioner.DockerClient, inst *domain.DatabaseInstance, script string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, walQuestionLimit)
	defer cancel()
	out, err := dbscript.Psql(ctx, script, dbscript.Run(containerSQL(dc, inst.Namespace)))
	return strings.TrimSpace(out), err
}

// closeWAL closes the segment holding the latest commits and waits until it and every earlier one is archived.
// Postgres archives some time after pg_switch_wal answers.
func (a *DockerBackupAdapter) closeWAL(ctx context.Context, inst *domain.DatabaseInstance) error {
	dc, err := a.dockerClient()
	if err != nil {
		return err
	}
	// The limit is for the whole of it, the switch included.
	waiting, cancel := context.WithTimeout(ctx, a.walArchived.Timeout)
	defer cancel()
	segment, err := askDatabase(waiting, dc, inst, switchWALSQL)
	if err != nil {
		return fmt.Errorf(wrappedPair, errWALNotSwitched, err)
	}
	if !walFileName.MatchString(segment) {
		return fmt.Errorf("%w: answered %q", errWALNotSwitched, segment)
	}
	err = a.walArchived.WaitUntilReady(waiting, "WAL segment "+segment+" archived", func(ctx context.Context) (bool, error) {
		pending, err := askDatabase(ctx, dc, inst, fmt.Sprintf(walPendingSQL, segment))
		if err == nil && pending == "off" {
			return false, errArchiveModeOff
		}
		return pending == "0", err
	})
	if err != nil {
		return fmt.Errorf(wrappedPair, ErrWALNotArchived, err)
	}
	return nil
}

// archiving reports a database that cannot archive: shipping what it did archive succeeds all the same.
func (a *DockerBackupAdapter) archiving(ctx context.Context, inst *domain.DatabaseInstance) error {
	dc, err := a.dockerClient()
	if err != nil {
		return err
	}
	failing, err := askDatabase(ctx, dc, inst, fmt.Sprintf(archiverFailingSQL, a.archiveStuckAfter.Milliseconds()))
	if err != nil {
		return fmt.Errorf("ask the database about its archiving: %w", err)
	}
	if failing == "t" {
		return errCannotArchive
	}
	return nil
}

// uploadArchived uploads each archived file and names those that are in the
// store, including when a later one failed.
func (a *DockerBackupAdapter) uploadArchived(ctx context.Context, dc provisioner.DockerClient, inst *domain.DatabaseInstance) ([]string, error) {
	a.mu.RLock()
	streamer := a.streamer
	a.mu.RUnlock()
	if streamer == nil {
		return nil, ErrNoStreamer
	}
	replaced, err := a.replacements(ctx, inst.ProjectID)
	if err != nil {
		return nil, err
	}
	prefix, err := a.walsPrefix(ctx, inst, replaced.latest())
	if err != nil {
		return nil, err
	}
	stream, err := containerFiles(ctx, dc, streamer, inst.Namespace, walArchivePath, walArchiveTarScript)
	if err != nil {
		return nil, fmt.Errorf(wrappedPair, ErrNoWALArchive, err)
	}
	defer stream.Close()
	return a.uploadTarred(ctx, stream, prefix)
}

// uploadTarred uploads the segments of the archive stream and reads it to the command's own end.
func (a *DockerBackupAdapter) uploadTarred(ctx context.Context, stream io.Reader, prefix string) ([]string, error) {
	reader := tar.NewReader(stream)
	var shipped []string
	for first := true; ; first = false {
		hdr, err := reader.Next()
		if err == io.EOF {
			if err = drainTar(stream); err == nil {
				return shipped, nil
			}
		}
		if err != nil {
			// Nothing came at all: there is no archive to read.
			if first {
				return shipped, fmt.Errorf(wrappedPair, ErrNoWALArchive, err)
			}
			return shipped, fmt.Errorf("read the WAL archive: %w", err)
		}
		name := walSegmentName(hdr)
		if !walFileName.MatchString(name) {
			continue
		}
		if err := a.uploadOneWAL(ctx, reader, prefix, name); err != nil {
			return shipped, err
		}
		shipped = append(shipped, name)
	}
}

// clearShipped removes shipped files from the container's archive.
func clearShipped(ctx context.Context, dc provisioner.DockerClient, container string, names []string) error {
	cmd := []string{"rm", "-f", "--"}
	for _, name := range names {
		cmd = append(cmd, walArchivePath+"/"+name)
	}
	code, err := dc.ExecInContainer(ctx, container, cmd)
	if err != nil {
		return fmt.Errorf("clear shipped WAL: %w", err)
	}
	if code != 0 {
		return fmt.Errorf("clear shipped WAL: rm exited %d", code)
	}
	return nil
}

// walSegmentName returns the base file name for a regular-file tar header, or
// "" for non-regular entries (directories, etc.) that should be skipped.
func walSegmentName(hdr *tar.Header) string {
	if hdr.Typeflag != tar.TypeReg {
		return ""
	}
	name := hdr.Name
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	return name
}

// uploadOneWAL gzips a single WAL segment read from reader and uploads it
// under prefix+name+".gz".
func (a *DockerBackupAdapter) uploadOneWAL(ctx context.Context, reader io.Reader, prefix, name string) error {
	data, err := io.ReadAll(reader)
	if err != nil {
		return fmt.Errorf("read WAL %s: %w", name, err)
	}
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	if _, err := writer.Write(data); err != nil {
		return fmt.Errorf("gzip WAL %s: %w", name, err)
	}
	if err := writer.Close(); err != nil {
		return fmt.Errorf("gzip WAL %s: %w", name, err)
	}
	if _, err := a.uploader.Upload(ctx, a.bucket, prefix+name+".gz", &compressed); err != nil {
		return fmt.Errorf("upload WAL %s: %w", name, err)
	}
	return nil
}
