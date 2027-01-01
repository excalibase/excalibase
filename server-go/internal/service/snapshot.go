package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/excalibase/provisioning-poc/internal/docbrowser"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/security"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type SnapshotService struct {
	store     storage.InstanceStore
	k8sClient k8s.KubeClient
	documents DocumentDumper
	spool     snapshotSpool
	slots     chan struct{} // nil: no cap
	locker    ExportLocker  // one dump at a time per project, across replicas
	// publication is the platform's realtime publication, left out of a dump.
	publication string
}

// DocumentDumper writes a DocumentDB project's collections in mongodump's
// layout (EXC-531); the document browser's gateway connector is one.
type DocumentDumper interface {
	DumpDocuments(ctx context.Context, projectID string, sink docbrowser.FileWriter) error
}

// ErrInvalidSnapshotRequest is an export request that names no dump pg_dump
// can stream back, or asks for schema only and data only at once.
var ErrInvalidSnapshotRequest = errors.New("invalid snapshot request")

func NewSnapshotService(store storage.InstanceStore, client k8s.KubeClient) *SnapshotService {
	return &SnapshotService{store: store, k8sClient: client, locker: &memoryExportLocker{}, publication: defaultPublicationName}
}

// ErrDocumentExportUnavailable is a DocumentDB project on an install that has no document export: a dump
// without the documents would be a snapshot with the data left out.
var ErrDocumentExportUnavailable = errors.New("snapshot export is not available for DocumentDB projects on this install")

// ErrExportInProgress is a second export of a project that is already being
// dumped. A dump reads the whole database, so one runs at a time per project.
var ErrExportInProgress = errors.New("a snapshot of this project is already being exported; wait for it to finish")

// SetPublicationName names the platform's realtime publication, as
// REALTIME_PUBLICATION_NAME does for registration.
func (s *SnapshotService) SetPublicationName(name string) {
	s.publication = name
}

// SetExportLocker shares the one-dump-per-project rule across replicas. Without
// it the rule holds within this process only.
func (s *SnapshotService) SetExportLocker(locker ExportLocker) {
	s.locker = locker
}

// PurgeSpool removes the staged files a crash left behind. Call it at startup,
// before any export runs.
func (s *SnapshotService) PurgeSpool() error {
	return s.spool.purge()
}

// SetMaxConcurrentExports caps the dumps running at once, each of which holds a
// platform lock connection; an export over the cap gets ErrTooManyExports.
func (s *SnapshotService) SetMaxConcurrentExports(limit int) {
	s.slots = make(chan struct{}, limit)
}

// SetSpool names the directory a DocumentDB export stages files in, and the
// most bytes all exports may hold there at once (0 means no cap, for tests).
func (s *SnapshotService) SetSpool(dir string, maxBytes int64) {
	s.spool = snapshotSpool{dir: dir, maxBytes: maxBytes}
}

// SpoolDir is the directory exports stage files in; empty is the system temp directory.
func (s *SnapshotService) SpoolDir() string {
	return s.spool.dir
}

// SetDocumentDumper wires the document export. Without it a DocumentDB
// project's export is refused rather than written without its documents.
func (s *SnapshotService) SetDocumentDumper(dumper DocumentDumper) {
	s.documents = dumper
}

// ExportsDocuments reports whether a DocumentDB project's export can carry
// its documents.
func (s *SnapshotService) ExportsDocuments() bool {
	return s.documents != nil
}

// snapshotNameFormat is project id, then timestamp.
const (
	snapshotNameFormat = "%s-%s"
	snapshotTimeLayout = "20060102-150405"
)

// snapshotExtensions are the files a snapshot's dump can be, by format.
var snapshotExtensions = map[string]string{"custom": ".dump", "plain": ".sql"}

// SnapshotExport is one validated export, ready to stream to a caller. Nothing
// of it is kept: the dump goes to the writer as it is produced.
type SnapshotExport struct {
	Filename  string
	projectID string
	locker    ExportLocker
	slots     chan struct{}
	stream    func(ctx context.Context, w io.Writer) error
}

// WriteTo streams the export into w. An error after bytes were written means
// the stream is incomplete.
func (e *SnapshotExport) WriteTo(ctx context.Context, w io.Writer) error {
	if e.slots != nil {
		select {
		case e.slots <- struct{}{}:
			defer func() { <-e.slots }()
		default:
			return ErrTooManyExports
		}
	}
	release, ok, err := e.locker.TryLock(ctx, e.projectID)
	if err != nil {
		return err
	}
	if !ok {
		return ErrExportInProgress
	}
	defer release()
	return e.stream(ctx, w)
}

// PrepareSnapshot checks the request and the project, and returns the export
// to stream. Every refusal happens here, before a byte is written.
func (s *SnapshotService) PrepareSnapshot(ctx context.Context, projectID string, req domain.SnapshotExportRequest) (*SnapshotExport, error) {
	// The id names the download, so it must be header-safe as well as a
	// plain path component.
	if _, err := security.SafePathComponent(projectID); err != nil || security.ValidateIdentifier(projectID) != nil {
		return nil, fmt.Errorf("invalid project id")
	}
	inst, err := s.store.FindByProjectID(projectID)
	if err != nil {
		return nil, storage.ReadFailed(theProject, err)
	}
	if inst == nil {
		return nil, fmt.Errorf("project not found: %s", projectID)
	}
	format, err := snapshotFormat(req)
	if err != nil {
		return nil, err
	}
	if inst.DatabaseName == "" {
		return nil, fmt.Errorf("project %s records no database name", projectID)
	}
	if inst.DocumentDB && s.documents == nil {
		return nil, ErrDocumentExportUnavailable
	}
	name := fmt.Sprintf(snapshotNameFormat, projectID, time.Now().UTC().Format(snapshotTimeLayout))
	dumpName := inst.DatabaseName + snapshotExtensions[format]
	command := pgDumpCommand(inst.DatabaseName, format, req)
	if inst.DocumentDB {
		return &SnapshotExport{Filename: name + bundleExtension, projectID: projectID, locker: s.locker, slots: s.slots, stream: func(ctx context.Context, w io.Writer) error {
			return s.writeDocumentBundle(ctx, inst, command, dumpName, w)
		}}, nil
	}
	return &SnapshotExport{Filename: name + snapshotExtensions[format], projectID: projectID, locker: s.locker, slots: s.slots, stream: func(ctx context.Context, w io.Writer) error {
		return s.streamDump(ctx, inst, command, w)
	}}, nil
}

// streamDump writes the project's pg_dump into w, without the platform's own
// entries (EXC-1334). The dump runs on the caller's goroutine, so a panic in it
// stays one the server recovers.
func (s *SnapshotService) streamDump(ctx context.Context, inst *domain.DatabaseInstance, command []string, w io.Writer) (err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	dump, sink := io.Pipe()
	copied := make(chan error, 1)
	go func() {
		copyErr := copyWithoutPlatformEntries(w, dump, s.publication)
		dump.CloseWithError(copyErr)
		if copyErr != nil {
			cancel() // a copy that stopped early ends the dump too
		}
		copied <- copyErr
	}()
	var dumpErr error
	defer func() {
		sink.CloseWithError(dumpErr)
		if copyErr := <-copied; copyErr != nil {
			err = copyErr
		}
	}()
	if failed := s.k8sClient.StreamExecInPod(ctx, inst.Namespace, inst.Infra.PostgresPrimaryPod(), defaultPostgresSuperuser, command, nil, sink); failed != nil {
		dumpErr = fmt.Errorf("pg_dump: %w", failed)
	}
	return dumpErr
}

func snapshotFormat(req domain.SnapshotExportRequest) (string, error) {
	format := req.Format
	if format == "" {
		format = "custom"
	}
	if _, ok := snapshotExtensions[format]; !ok {
		return "", fmt.Errorf("%w: format must be custom or plain", ErrInvalidSnapshotRequest)
	}
	if req.SchemaOnly && req.DataOnly {
		return "", fmt.Errorf("%w: schema only and data only cannot both be asked for", ErrInvalidSnapshotRequest)
	}
	return format, nil
}

func pgDumpCommand(database, format string, req domain.SnapshotExportRequest) []string {
	// Project Admins download the dump, and only auth_admin reaches the end
	// users' tables (EXC-628). -t outranks --exclude-schema, so the auth
	// tables are excluded by name as well.
	cmd := []string{"pg_dump", "-U", "postgres", "-d", database, fmt.Sprintf("--format=%s", format),
		"--exclude-schema=auth", "--exclude-table=auth.*",
		// The platform's own schemas, which a load cannot create (EXC-1334).
		"--exclude-schema=excalibase", "--exclude-table=excalibase.*",
		"--exclude-schema=excalibase_cdc", "--exclude-table=excalibase_cdc.*",
		"--exclude-schema=excalibase_claim", "--exclude-table=excalibase_claim.*"}
	if req.SchemaOnly {
		cmd = append(cmd, "--schema-only")
	}
	if req.DataOnly {
		cmd = append(cmd, "--data-only")
	}
	for _, t := range req.Tables {
		cmd = append(cmd, "-t", t)
	}
	for _, t := range req.ExcludeTables {
		cmd = append(cmd, "-T", t)
	}
	return cmd
}
