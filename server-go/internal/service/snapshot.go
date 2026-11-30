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
	return &SnapshotService{store: store, k8sClient: client}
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

// snapshotExtensions are the files a snapshot's dump can be, by format.
var snapshotExtensions = map[string]string{"custom": ".dump", "plain": ".sql"}

// SnapshotExport is one validated export, ready to stream to a caller. Nothing
// of it is kept: the dump goes to the writer as it is produced.
type SnapshotExport struct {
	Filename string
	stream   func(ctx context.Context, w io.Writer) error
}

// WriteTo streams the export into w. An error after bytes were written means
// the stream is incomplete.
func (e *SnapshotExport) WriteTo(ctx context.Context, w io.Writer) error {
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
	if err != nil || inst == nil {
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
		return nil, fmt.Errorf("project %s is a DocumentDB project and this platform cannot export its documents", projectID)
	}
	name := fmt.Sprintf("%s-%s", projectID, time.Now().UTC().Format("20060102-150405"))
	dumpName := inst.DatabaseName + snapshotExtensions[format]
	command := pgDumpCommand(inst.DatabaseName, format, req)
	if inst.DocumentDB {
		return &SnapshotExport{Filename: name + bundleExtension, stream: func(ctx context.Context, w io.Writer) error {
			return s.writeDocumentBundle(ctx, inst, command, dumpName, w)
		}}, nil
	}
	return &SnapshotExport{Filename: name + snapshotExtensions[format], stream: func(ctx context.Context, w io.Writer) error {
		return s.streamDump(ctx, inst, command, w)
	}}, nil
}

func (s *SnapshotService) streamDump(ctx context.Context, inst *domain.DatabaseInstance, command []string, w io.Writer) error {
	if err := s.k8sClient.StreamExecInPod(ctx, inst.Namespace, inst.ProjectID+"-postgres-1", "postgres", command, nil, w); err != nil {
		return fmt.Errorf("pg_dump: %w", err)
	}
	return nil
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
		"--exclude-schema=auth", "--exclude-table=auth.*"}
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
