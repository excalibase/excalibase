package handler

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/iam/decision"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	testOrg        = "org-mine"
	testProject    = "prj-abcdefghijkl"
	otherProject   = "prj-zzzzzzzzzzzz"
	siblingOwn     = "prj-cdefghijklmn"
	testDBInternal = "proj-aaaaaaaaaa"
	testDBExternal = "db-public1"
)

// fakeDirectory knows one project of org-mine, with one database that has an internal key and a public id, and one
// project of another org.
type fakeDirectory struct {
	failWith error
	asked    *int
}

func (d fakeDirectory) count() {
	if d.asked != nil {
		*d.asked++
	}
}

func (d fakeDirectory) FindProject(_ context.Context, id string) (*domain.Project, error) {
	d.count()
	switch {
	case d.failWith != nil:
		return nil, d.failWith
	case id == testProject || id == siblingOwn:
		return &domain.Project{ID: id, OrgID: testOrg}, nil
	case id == otherProject:
		return &domain.Project{ID: id, OrgID: "org-other"}, nil
	}
	return nil, storage.ErrContainerNotFound
}

func (d fakeDirectory) ProjectForDatabase(_ context.Context, key string) (*domain.Project, error) {
	d.count()
	if key == testDBInternal {
		return &domain.Project{ID: testProject, OrgID: testOrg}, nil
	}
	return nil, sql.ErrNoRows
}

func (d fakeDirectory) DatabaseKey(_ context.Context, alias string) (string, bool, error) {
	d.count()
	if alias == testDBInternal || alias == testDBExternal {
		return testDBInternal, true, nil
	}
	return "", false, nil
}

func documentOf(effect string, actions []string, resources ...string) iam.Document {
	return iam.Document{Version: iam.DocumentVersion, Statements: []iam.Statement{{Effect: iam.Effect(effect), Actions: actions, Resources: resources}}}
}

func TestEverySpellingOfADatabaseIsStoredAsItsKey(t *testing.T) {
	for _, spelling := range []string{testDBInternal, testDBExternal} {
		doc := documentOf("allow", []string{"database:Get"}, "project/"+testProject+"/database/"+spelling+"/*")
		got, err := normaliseDocument(t.Context(), fakeDirectory{}, testOrg, doc)
		if err != nil {
			t.Fatalf("%s: %v", spelling, err)
		}
		if want := "project/" + testProject + "/database/" + testDBInternal + "/*"; got.Statements[0].Resources[0] != want {
			t.Errorf("%s stored as %q, want %q", spelling, got.Statements[0].Resources[0], want)
		}
	}
}

func TestAProjectIsNamedByItsContainerIDOnly(t *testing.T) {
	for _, name := range []string{"project/" + testDBExternal, "project/" + testDBInternal + "/*", "project/proj-old"} {
		_, err := normaliseDocument(t.Context(), fakeDirectory{}, testOrg, documentOf("allow", []string{"app:Get"}, name))
		if !errors.Is(err, errProjectByID) {
			t.Errorf("%s = %v, want the container id rule", name, err)
		}
	}
}

func TestForeignAndUnknownIDsLookTheSame(t *testing.T) {
	cases := map[string]string{
		"database of a sibling project":  "project/" + siblingOwn + "/database/" + testDBInternal,
		"unknown project":                "project/prj-bcdefghijklm",
		"project of another org":         "project/" + otherProject,
		"database that does not exist":   "project/" + testProject + "/database/db-nope",
		"database in another project":    "project/" + otherProject + "/database/" + testDBInternal,
		"another project's db by prj id": "project/" + testProject + "/database/proj-elsewhere",
	}
	var first error
	for name, resource := range cases {
		_, err := normaliseDocument(t.Context(), fakeDirectory{}, testOrg, documentOf("allow", []string{"app:Get"}, resource))
		if !errors.Is(err, errUnknownProject) || err.Error() != errUnknownResource {
			t.Errorf("%s = %v, want the one refusal", name, err)
		}
		if first == nil {
			first = err
		}
	}
}

func TestAFailedLookupIsNotTakenForAnUnknownID(t *testing.T) {
	boom := errors.New("pool busy")
	_, err := normaliseDocument(t.Context(), fakeDirectory{failWith: boom}, testOrg, documentOf("allow", []string{"app:Get"}, "project/"+testProject))
	if !errors.Is(err, boom) || errors.Is(err, errUnknownProject) {
		t.Fatalf("a failing directory read as %v", err)
	}
}

func TestNamesThatAreNotLookedUpPassUnchanged(t *testing.T) {
	names := []string{"*", "org", "project/*", "project/" + testProject + "/*", "project/" + testProject + "/function/any-name", "project/" + testProject + "/bucket/b", "policy/x", "serviceaccount/sa-1"}
	got, err := normaliseDocument(t.Context(), fakeDirectory{}, testOrg, documentOf("allow", []string{"app:Get"}, names...))
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range names {
		if got.Statements[0].Resources[i] != want {
			t.Errorf("%q became %q", want, got.Statements[0].Resources[i])
		}
	}
}

func TestADenyOfCreatingADatabaseCannotSitOnADatabase(t *testing.T) {
	under := "project/" + testProject + "/database/" + testDBInternal + "/*"
	for name, actions := range map[string][]string{"exact": {"database:Create"}, "service": {"database:*"}, "everything": {"*"}} {
		_, err := normaliseDocument(t.Context(), fakeDirectory{}, testOrg, documentOf("deny", actions, under))
		if !errors.Is(err, errDenyOfCreate) {
			t.Errorf("deny %s on a database = %v, want refused", name, err)
		}
	}
	for name, doc := range map[string]iam.Document{
		"deny of another database action": documentOf("deny", []string{"database:Get"}, under),
		"deny of create on the project":   documentOf("deny", []string{"database:*"}, "project/"+testProject+"/*"),
		"allow of create on a database":   documentOf("allow", []string{"database:Create"}, under),
	} {
		if _, err := normaliseDocument(t.Context(), fakeDirectory{}, testOrg, doc); err != nil {
			t.Errorf("%s = %v, want accepted", name, err)
		}
	}
}

// The rule above holds only while the decision names database:Create's resource as the project; this pins the two.
func TestDecisionNamesDatabaseCreateByTheProject(t *testing.T) {
	var row routepolicy.Row
	for _, candidate := range routepolicy.Table() {
		if candidate.Action == authz.DatabaseCreate && candidate.Param == routepolicy.ParamProject {
			row = candidate
		}
	}
	if row.Pattern == "" {
		t.Fatal("no route creates a database in a project")
	}
	match := routepolicy.Match{Row: row, Params: map[string]string{"projectId": testProject}}
	resource := decision.Resolve(t.Context(), fakeDecisionDirectory{fakeDirectory{}}, match, "")
	if resource.Name != "project/"+testProject {
		t.Fatalf("database:Create resolves to %q, so containerDatabaseActions is stale", resource.Name)
	}
	for _, action := range containerDatabaseActions {
		if !iam.NamesAction([]string{string(action)}, action) {
			t.Fatalf("%s is not an action", action)
		}
	}
}

type fakeDecisionDirectory struct{ fakeDirectory }

func (fakeDecisionDirectory) FindOrgByID(context.Context, string) (*domain.Org, error) {
	return &domain.Org{ID: testOrg}, nil
}

func TestScopesAreStoredInTheirCanonicalForm(t *testing.T) {
	ok, err := normaliseScope(t.Context(), fakeDirectory{}, testOrg, "project/"+testProject)
	if err != nil || ok != "project/"+testProject {
		t.Fatalf("a project of the org = %q, %v", ok, err)
	}
	if got, err := normaliseScope(t.Context(), fakeDirectory{}, testOrg, "*"); err != nil || got != "*" {
		t.Fatalf("the whole org = %q, %v", got, err)
	}
	for _, bad := range []string{"project/" + testProject + "/database/x", "org", "project/", "other"} {
		if _, err := normaliseScope(t.Context(), fakeDirectory{}, testOrg, bad); err == nil {
			t.Errorf("scope %q was accepted", bad)
		}
	}
	if _, err := normaliseScope(t.Context(), fakeDirectory{}, testOrg, "project/"+otherProject); !errors.Is(err, errUnknownProject) {
		t.Errorf("a scope in another org's project = %v", err)
	}
}

func TestADocumentNamingOneProjectManyTimesAsksTheDirectoryOnce(t *testing.T) {
	asked := 0
	names := make([]string, 0, 60)
	for range 30 {
		names = append(names, "project/"+testProject+"/app/x", "project/"+testProject+"/database/"+testDBExternal+"/*")
	}
	_, err := normaliseDocument(t.Context(), fakeDirectory{asked: &asked}, testOrg, documentOf("allow", []string{"app:Get"}, names...))
	if err != nil {
		t.Fatal(err)
	}
	if want := 3; asked != want {
		t.Errorf("directory asked %d times, want %d (project, database key, database owner)", asked, want)
	}
}
