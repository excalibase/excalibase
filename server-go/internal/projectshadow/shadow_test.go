package projectshadow

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

func database() domain.DatabaseInstance {
	return domain.DatabaseInstance{ProjectID: "proj-a", OrgID: "org-1", OwnerID: "u-1", ProjectName: "Shop", Namespace: "ns-a", Status: "ACTIVE"}
}

func container() domain.Project {
	return domain.Project{ID: "prj-aaaaaaaaaaaa", OrgID: "org-1", OwnerID: "u-1", Name: "Shop", Namespace: "ns-a", Status: domain.ProjectActive}
}

func fields(found []Mismatch) []string {
	var names []string
	for _, m := range found {
		names = append(names, m.Field)
	}
	return names
}

func TestCompareFindsNothingWhenTheyAgree(t *testing.T) {
	if found := Compare(database(), container()); len(found) != 0 {
		t.Fatalf("agreeing rows differ: %v", found)
	}
}

func TestCompareNamesEveryColumnThatDiffers(t *testing.T) {
	db, project := database(), container()
	project.OrgID, project.OwnerID, project.Name, project.Namespace = "org-2", "u-2", "Other", "ns-b"
	project.Status = domain.ProjectDeleting
	due := time.Now()
	project.DeletionDueAt = &due
	got := fields(Compare(db, project))
	want := []string{"org_id", "owner_id", "name", "namespace", "status", "deletion_due_at"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func TestCompareMapsDatabaseStatusLikeTheTrigger(t *testing.T) {
	db := database()
	for status, want := range map[string]domain.ProjectStatus{
		"PAUSED": domain.ProjectActive, "FAILED": domain.ProjectActive, "PENDING_DELETION": domain.ProjectPendingDeletion,
		"DELETING": domain.ProjectDeleting, "BACKUPS_PENDING_DELETE": domain.ProjectBackupsPendingDelete,
	} {
		db.Status = status
		project := container()
		project.Status = want
		if found := Compare(db, project); len(found) != 0 {
			t.Errorf("status %s must map to %s: %v", status, want, found)
		}
	}
}

type fakeReader struct {
	project   domain.Project
	databases int
	err       error
}

func (f fakeReader) FindProject(context.Context, string) (*domain.Project, error) {
	return &f.project, f.err
}
func (f fakeReader) ProjectForDatabase(context.Context, string) (*domain.Project, error) {
	return &f.project, f.err
}
func (f fakeReader) ProjectsOfOrg(context.Context, string) ([]domain.Project, error) {
	return []domain.Project{f.project}, f.err
}
func (f fakeReader) DatabasesInProject(context.Context, string) (int, error) {
	return f.databases, f.err
}

type fakeDatabases struct {
	inst  domain.DatabaseInstance
	err   error
	calls int
}

func (f *fakeDatabases) FindByProjectID(string) (*domain.DatabaseInstance, error) {
	f.calls++
	return &f.inst, f.err
}

type recorder struct{ got []Mismatch }

func (r *recorder) report(m Mismatch) { r.got = append(r.got, m) }

func TestShadowReadReportsMismatch(t *testing.T) {
	project := container()
	project.Name = "edited behind the back"
	databases := &fakeDatabases{inst: database()}
	rec := &recorder{}
	reader := NewReader(fakeReader{project: project, databases: 1}, databases, features.NewStatic(features.ProjectStoreShadow), rec.report)

	got, err := reader.ProjectForDatabase(context.Background(), "proj-a")
	if err != nil || got.Name != "edited behind the back" {
		t.Fatalf("the read still answers from the container: %+v %v", got, err)
	}
	if len(rec.got) != 1 || rec.got[0].Field != "name" || rec.got[0].DatabaseID != "proj-a" || rec.got[0].ProjectID != project.ID {
		t.Fatalf("one mismatch on name, naming both ids: %+v", rec.got)
	}
}

func TestShadowReadIsSilentWhenTheFlagIsOff(t *testing.T) {
	project := container()
	project.Name = "differs"
	databases := &fakeDatabases{inst: database()}
	rec := &recorder{}
	reader := NewReader(fakeReader{project: project, databases: 1}, databases, features.NewStatic(), rec.report)

	if _, err := reader.ProjectForDatabase(context.Background(), "proj-a"); err != nil {
		t.Fatal(err)
	}
	if len(rec.got) != 0 || databases.calls != 0 {
		t.Fatalf("flag off: no database read (%d) and no report (%v)", databases.calls, rec.got)
	}
}

func TestShadowReadSkipsAContainerWithTwoDatabases(t *testing.T) {
	project := container()
	project.Name = "differs"
	rec := &recorder{}
	reader := NewReader(fakeReader{project: project, databases: 2}, &fakeDatabases{inst: database()}, features.NewStatic(features.ProjectStoreShadow), rec.report)

	if _, err := reader.ProjectForDatabase(context.Background(), "proj-a"); err != nil {
		t.Fatal(err)
	}
	if len(rec.got) != 0 {
		t.Fatalf("a container with two databases is not mirrored from one: %v", rec.got)
	}
}

func TestShadowReadReportsAFailedDatabaseLookupAndStillAnswers(t *testing.T) {
	rec := &recorder{}
	reader := NewReader(fakeReader{project: container(), databases: 1}, &fakeDatabases{err: errors.New("down")}, features.NewStatic(features.ProjectStoreShadow), rec.report)

	got, err := reader.ProjectForDatabase(context.Background(), "proj-a")
	if err != nil || got == nil {
		t.Fatalf("the answer does not depend on the shadow: %v %v", got, err)
	}
	if len(rec.got) != 1 || rec.got[0].Field != "database_lookup" {
		t.Fatalf("the failure is reported, not swallowed: %+v", rec.got)
	}
}

func TestShadowReadPassesAnErrorThrough(t *testing.T) {
	reader := NewReader(fakeReader{err: storage.ErrContainerNotFound}, &fakeDatabases{}, features.NewStatic(features.ProjectStoreShadow), (&recorder{}).report)
	if _, err := reader.ProjectForDatabase(context.Background(), "proj-a"); !errors.Is(err, storage.ErrContainerNotFound) {
		t.Fatalf("got %v", err)
	}
}

func TestLogReportNamesBothIdsAndTheField(t *testing.T) {
	var out bytes.Buffer
	log.SetOutput(&out)
	defer log.SetOutput(os.Stderr)
	LogReport(Mismatch{DatabaseID: "proj-a", ProjectID: "prj-aaaaaaaaaaaa", Field: "name", Database: "A", Project: "B"})
	for _, want := range []string{"project shadow mismatch", "proj-a", "prj-aaaaaaaaaaaa", "field=name"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the line must carry %q: %s", want, out.String())
		}
	}
}
