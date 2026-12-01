// Package projectshadow compares a project container with the database row it
// mirrors, wherever a container fact is read, while the container is still
// being introduced (EXC-764 R2). It only reports: the answer always comes from
// the container, and a failure of the comparison never fails the read.
package projectshadow

import (
	"context"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Mismatch is one column on which the container and its database disagree.
type Mismatch struct {
	DatabaseID string
	ProjectID  string
	Field      string
	Database   string
	Project    string
}

// DatabaseFinder reads the database row.
type DatabaseFinder interface {
	FindByProjectID(projectID string) (*domain.DatabaseInstance, error)
}

// StatusOf maps a database status onto the container statuses the way the
// mirror triggers do: only the teardown states carry over.
func StatusOf(databaseStatus string) domain.ProjectStatus {
	switch domain.ProjectStatus(databaseStatus) {
	case domain.ProjectPendingDeletion, domain.ProjectDeleting, domain.ProjectBackupsPendingDelete:
		return domain.ProjectStatus(databaseStatus)
	}
	return domain.ProjectActive
}

// Compare lists the columns of a database row that its container does not copy.
func Compare(inst domain.DatabaseInstance, project domain.Project) []Mismatch {
	var found []Mismatch
	differ := func(field, database, container string) {
		if database != container {
			found = append(found, Mismatch{DatabaseID: inst.ProjectID, ProjectID: project.ID, Field: field, Database: database, Project: container})
		}
	}
	differ("org_id", inst.OrgID, project.OrgID)
	differ("owner_id", inst.OwnerID, project.OwnerID)
	differ("name", inst.ProjectName, project.Name)
	differ("namespace", inst.Namespace, project.Namespace)
	differ("status", string(StatusOf(inst.Status)), string(project.Status))
	differ("deletion_scheduled_at", stamp(inst.DeletionScheduledAt), stamp(project.DeletionScheduledAt))
	differ("deletion_due_at", stamp(inst.DeletionDueAt), stamp(project.DeletionDueAt))
	return found
}

func stamp(at *time.Time) string {
	if at == nil {
		return ""
	}
	return at.UTC().Format(time.RFC3339Nano)
}

// Reader answers container reads and, with the flag on, reports differences.
type Reader struct {
	inner     storage.ProjectReader
	databases DatabaseFinder
	flags     features.Flags
	report    func(Mismatch)
}

// NewReader wraps a ProjectReader. report is called once per mismatch.
func NewReader(inner storage.ProjectReader, databases DatabaseFinder, flags features.Flags, report func(Mismatch)) *Reader {
	return &Reader{inner: inner, databases: databases, flags: flags, report: report}
}

// ProjectForDatabase is the container of a database, compared with the row.
func (r *Reader) ProjectForDatabase(ctx context.Context, databaseID string) (*domain.Project, error) {
	project, err := r.inner.ProjectForDatabase(ctx, databaseID)
	if err != nil || !features.Enabled(ctx, r.flags, features.ProjectStoreShadow) {
		return project, err
	}
	r.compare(ctx, databaseID, project)
	return project, nil
}

func (r *Reader) compare(ctx context.Context, databaseID string, project *domain.Project) {
	count, err := r.inner.DatabasesInProject(ctx, project.ID)
	if err == nil && count != 1 {
		return // a container with several databases is not mirrored from one of them
	}
	inst, lookupErr := r.databases.FindByProjectID(databaseID)
	if err != nil || lookupErr != nil || inst == nil {
		reason := "database row unreadable"
		if err != nil {
			reason = err.Error()
		} else if lookupErr != nil {
			reason = lookupErr.Error()
		}
		r.report(Mismatch{DatabaseID: databaseID, ProjectID: project.ID, Field: "database_lookup", Project: reason})
		return
	}
	for _, mismatch := range Compare(*inst, *project) {
		r.report(mismatch)
	}
}

// FindProject, ProjectsOfOrg and DatabasesInProject pass through: only reads
// that resolve a database to its container have a row to compare with.
func (r *Reader) FindProject(ctx context.Context, id string) (*domain.Project, error) {
	return r.inner.FindProject(ctx, id)
}

func (r *Reader) ProjectsOfOrg(ctx context.Context, orgID string) ([]domain.Project, error) {
	return r.inner.ProjectsOfOrg(ctx, orgID)
}

func (r *Reader) DatabasesInProject(ctx context.Context, projectID string) (int, error) {
	return r.inner.DatabasesInProject(ctx, projectID)
}

// LogReport is the report the server uses: one warning line per mismatch.
func LogReport(m Mismatch) {
	log.Printf("WARN: project shadow mismatch database=%s project=%s field=%s database_value=%q project_value=%q",
		m.DatabaseID, m.ProjectID, m.Field, m.Database, m.Project)
}
