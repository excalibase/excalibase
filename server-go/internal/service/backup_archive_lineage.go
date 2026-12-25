package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// An in-place restore recovers into the same archive on a new timeline, so an
// archive holds branches that later history does not descend from. Left to
// itself the operator takes the latest base backup before targetTime, on a
// discarded branch or not, and recovery from it cannot start. The restore
// therefore names the timeline that was live at targetTime and a backup on it.

var (
	// ErrRestoreTargetNoBackup refuses a time no backup can be replayed to.
	ErrRestoreTargetNoBackup = errors.New("restore refused: no backup of this database precedes targetTime on the history that was live then; choose a later time, or restore from a backup")
	// ErrRestoreBackupOffHistory refuses a backup and a time that lie on
	// different branches of the database's history.
	ErrRestoreBackupOffHistory = errors.New("restore refused: the chosen backup is not part of the history that was live at targetTime; choose another backup, or restore to the time alone")
)

// ArchiveReader reads a project's backup archive.
type ArchiveReader interface {
	List(ctx context.Context, bucket, prefix string) ([]S3Object, error)
	Download(ctx context.Context, bucket, key string) (io.ReadCloser, error)
}

// ArchiveReaderFactory opens the store backups are written to.
type ArchiveReaderFactory func(ctx context.Context, creds *domain.S3Credentials) (ArchiveReader, error)

// AWSArchiveReaderFactory is the production ArchiveReaderFactory.
func AWSArchiveReaderFactory(usePathStyle bool) ArchiveReaderFactory {
	return func(ctx context.Context, creds *domain.S3Credentials) (ArchiveReader, error) {
		return NewAWSS3Uploader(ctx, AWSS3UploaderConfig{
			AccessKeyID:     creds.AccessKeyID,
			SecretAccessKey: creds.SecretAccessKey,
			Region:          creds.Region,
			Endpoint:        creds.Endpoint,
			UsePathStyle:    usePathStyle,
		})
	}
}

// SetArchiveReader wires how restores read the archive's timelines.
// Wiring only: called before the server serves, so it takes no lock.
func (a *K8sBackupAdapter) SetArchiveReader(open ArchiveReaderFactory) { a.archiveReader = open }

var historyFileName = regexp.MustCompile(`^([0-9A-F]{8})\.history(\.gz)?$`)

// archivePrefix is the object prefix of one archive of a project.
func archivePrefix(bucket, projectID, archive string) string {
	root := strings.TrimPrefix(k8s.ArchiveDestinationPath(bucket, projectID, archive), "s3://"+bucket+"/")
	return root + "/" + k8s.ArchiveServerName(archive) + "/"
}

// projectArchive is one archive of the source, opened for reading.
type projectArchive struct {
	reader         ArchiveReader
	bucket, prefix string
}

func (p projectArchive) read(ctx context.Context, key string) ([]byte, error) {
	body, err := p.reader.Download(ctx, p.bucket, key)
	if err != nil {
		return nil, err
	}
	defer func() { _ = body.Close() }()
	return readArchiveFile(body, key)
}

type timelineFile struct {
	timeline int
	key      string
	written  time.Time
}

func (p projectArchive) histories(ctx context.Context) ([]timelineFile, error) {
	objects, err := p.reader.List(ctx, p.bucket, p.prefix+"wals/")
	if err != nil {
		return nil, err
	}
	var files []timelineFile
	for _, object := range objects {
		match := historyFileName.FindStringSubmatch(path.Base(object.Key))
		if match == nil {
			continue
		}
		timeline, err := strconv.ParseUint(match[1], 16, 31)
		if err != nil {
			return nil, fmt.Errorf("history file %s: %w", object.Key, err)
		}
		files = append(files, timelineFile{timeline: int(timeline), key: object.Key, written: object.LastModified})
	}
	return files, nil
}

// lineage is the history that was live at one moment: its timeline and the
// WAL position at which each ancestor was left.
type lineage struct {
	timeline int
	left     map[int]uint64
}

func (l lineage) holds(b archivedBackup) bool {
	if b.timeline == l.timeline {
		return true
	}
	leftAt, ancestor := l.left[b.timeline]
	return ancestor && b.endLSN <= leftAt
}

// liveAt is the history of the newest timeline that existed at target.
func (p projectArchive) liveAt(ctx context.Context, files []timelineFile, target time.Time) (lineage, error) {
	live := timelineFile{timeline: 1}
	for _, file := range files {
		if !file.written.After(target) && file.timeline > live.timeline {
			live = file
		}
	}
	return p.lineageOf(ctx, live)
}

// lineageOf is the history of the timeline file records; a file with no key is the first timeline.
func (p projectArchive) lineageOf(ctx context.Context, file timelineFile) (lineage, error) {
	if file.key == "" {
		return lineage{timeline: file.timeline}, nil
	}
	data, err := p.read(ctx, file.key)
	if err != nil {
		return lineage{}, err
	}
	left, err := parseTimelineHistory(data)
	if err != nil {
		return lineage{}, fmt.Errorf(whatFailedFormat, file.key, err)
	}
	return lineage{timeline: file.timeline, left: left}, nil
}

// backup reads one base backup's backup.info.
func (p projectArchive) backup(ctx context.Context, key string) (archivedBackup, bool, error) {
	data, err := p.read(ctx, key)
	if err != nil {
		return archivedBackup{}, false, err
	}
	backup, done, err := parseBackupInfo(data)
	if err != nil {
		return archivedBackup{}, false, fmt.Errorf(whatFailedFormat, key, err)
	}
	return backup, done, nil
}

// backupKeys are the backup.info objects by backup id.
func (p projectArchive) backupKeys(ctx context.Context) (map[string]string, error) {
	objects, err := p.reader.List(ctx, p.bucket, p.prefix+"base/")
	if err != nil {
		return nil, err
	}
	keys := map[string]string{}
	for _, object := range objects {
		if path.Base(object.Key) == "backup.info" {
			keys[path.Base(path.Dir(object.Key))] = object.Key
		}
	}
	return keys, nil
}

// timelineHolding is the timeline to recover along to target when lived was live then. Postgres reaches a
// time only by replaying a later commit, and a timeline a restore left may have none (EXC-1268). The current
// one is used where it is proven to hold everything lived did at target: it holds a backup of that history
// which ended after target. Otherwise lived stands.
func (p projectArchive) timelineHolding(ctx context.Context, files []timelineFile, lived int, target time.Time) (int, error) {
	current, then := timelineFile{timeline: 1}, timelineFile{timeline: 1}
	for _, file := range files {
		if file.timeline > current.timeline {
			current = file
		}
		if file.timeline == lived {
			then = file
		}
	}
	if current.timeline == lived {
		return lived, nil
	}
	now, err := p.lineageOf(ctx, current)
	if err != nil {
		return 0, err
	}
	old, err := p.lineageOf(ctx, then)
	if err != nil {
		return 0, err
	}
	keys, err := p.backupKeys(ctx)
	if err != nil {
		return 0, err
	}
	for _, id := range slices.Sorted(maps.Keys(keys)) {
		backup, done, err := p.backup(ctx, keys[id])
		if err != nil {
			return 0, err
		}
		if done && !backup.endTime.Before(target) && old.holds(backup) && now.holds(backup) {
			return current.timeline, nil
		}
	}
	return lived, nil
}

// latestBackup is the id of the newest backup on live that ended before target.
func (p projectArchive) latestBackup(ctx context.Context, live lineage, target time.Time) (string, error) {
	keys, err := p.backupKeys(ctx)
	if err != nil {
		return "", err
	}
	// Ids are the backups' start times, so reverse order is newest first.
	for _, id := range slices.Backward(slices.Sorted(maps.Keys(keys))) {
		backup, done, err := p.backup(ctx, keys[id])
		if err != nil {
			return "", err
		}
		if done && backup.endTime.Before(target) && live.holds(backup) {
			return id, nil
		}
	}
	return "", ErrRestoreTargetNoBackup
}

// requireBackupBefore refuses a moment an archive a major upgrade began has no backup before: the operator
// would learn it only once a database being replaced is gone. Such an archive starts on timeline 1.
func (p projectArchive) requireBackupBefore(ctx context.Context, target time.Time) error {
	_, err := p.latestBackup(ctx, lineage{timeline: 1}, target)
	return err
}

// timelineOf is the timeline recovery follows from the chosen backup: the one
// live at targetTime, or the backup's own when it is restored as it was.
func (p projectArchive) timelineOf(ctx context.Context, files []timelineFile, id string, target *domain.ZonedTime) (int, error) {
	keys, err := p.backupKeys(ctx)
	if err != nil {
		return 0, err
	}
	key, held := keys[id]
	if !held {
		return 0, fmt.Errorf("%w: %s is no longer in the backup store", ErrRestoreBackupUnusable, id)
	}
	backup, done, err := p.backup(ctx, key)
	if err != nil {
		return 0, err
	}
	if !done {
		return 0, fmt.Errorf("%w: %s did not complete", ErrRestoreBackupUnusable, id)
	}
	if target == nil {
		return backup.timeline, nil
	}
	live, err := p.liveAt(ctx, files, target.Time)
	if err != nil {
		return 0, err
	}
	if !live.holds(backup) {
		return 0, ErrRestoreBackupOffHistory
	}
	return live.timeline, nil
}

// onLiveHistory returns target with the timeline, and for a time alone the
// backup, that recovery must use. A time on an archive with a single timeline
// has no branches to choose between and target is returned as is, as is a
// target that names neither a time nor a backup. target is not modified.
func (a *K8sBackupAdapter) onLiveHistory(ctx context.Context, src *domain.DatabaseInstance, archive string,
	req domain.RestoreRequest, target map[string]interface{}) (map[string]interface{}, error) {
	id, byID := target["backupID"].(string)
	if a.archiveReader == nil || (!byID && req.TargetTime == nil) {
		return target, nil
	}
	store, ok := a.backupStorage()
	if !ok {
		return nil, ErrBackupStorageNotConfigured
	}
	reader, err := a.archiveReader(ctx, store)
	if err != nil {
		return nil, fmt.Errorf(openStoreFormat, err)
	}
	source := projectArchive{reader: reader, bucket: store.Bucket, prefix: archivePrefix(store.Bucket, src.ProjectID, archive)}
	files, err := source.histories(ctx)
	if err != nil {
		return nil, err
	}
	// A backup restored as it was is put back on its own timeline even before
	// the archive has branches: the recovery makes one, and "latest" would then
	// leave the backup's history (EXC-1265).
	asItWas := byID && req.TargetTime == nil
	if len(files) == 0 && !asItWas {
		if archive == "" || byID {
			return target, nil
		}
		return target, source.requireBackupBefore(ctx, req.TargetTime.Time)
	}
	if req.TargetTime != nil {
		if err := a.refuseAbandonedTime(ctx, src.ProjectID, files, req.TargetTime.Time); err != nil {
			return nil, err
		}
	}
	var timeline int
	if byID {
		timeline, err = source.timelineOf(ctx, files, id, req.TargetTime)
	} else {
		var live lineage
		if live, err = source.liveAt(ctx, files, req.TargetTime.Time); err == nil {
			timeline = live.timeline
			id, err = source.latestBackup(ctx, live, req.TargetTime.Time)
		}
	}
	if err != nil {
		return nil, err
	}
	if req.TargetTime != nil {
		if timeline, err = source.timelineHolding(ctx, files, timeline, req.TargetTime.Time); err != nil {
			return nil, err
		}
	}
	pinned := maps.Clone(target)
	pinned["backupID"], pinned["targetTLI"] = id, strconv.Itoa(timeline)
	return pinned, nil
}

// ReadsArchiveTimelines reports whether an archive reader is wired.
func (a *K8sBackupAdapter) ReadsArchiveTimelines() bool { return a.archiveReader != nil }
