package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// asBoundToken posts as the org member with a token that is limited to one project.
func (f *containerAddFixture) asBoundToken(project, boundTo string) *httptest.ResponseRecorder {
	return f.asBoundTokenWith(project, boundTo, addPostgresBody)
}

func (f *containerAddFixture) asBoundTokenWith(project, boundTo, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/projects/"+project+"/databases", strings.NewReader(body))
	ctx := auth.SetUser(req.Context(), &domain.User{ID: containerUser, Role: "user"})
	ctx = auth.SetToken(ctx, &domain.AccessToken{UserID: containerUser, ProjectID: boundTo, Scopes: "read,write"})
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, req.WithContext(ctx))
	return w
}

func TestABoundTokenAddsTheFirstDatabaseOfItsEmptyProject(t *testing.T) {
	f := newContainerAddFixture(t, domain.OrgRoleAdmin)
	project := f.emptyProject(t)

	w := f.asBoundToken(project, project)
	if w.Code != http.StatusOK {
		t.Fatalf("first database with a token of the project: %d %s", w.Code, w.Body)
	}
	if n, _ := f.projects.DatabasesInProject(context.Background(), project); n != 1 {
		t.Fatalf("the project holds %d databases, want 1", n)
	}
}

func TestABoundTokenCannotAddASecondDatabase(t *testing.T) {
	f := newContainerAddFixture(t, domain.OrgRoleAdmin)
	project := f.emptyProject(t)
	if w := f.post(project, addPostgresBody, ""); w.Code != http.StatusOK {
		t.Fatalf("first database: %d %s", w.Code, w.Body)
	}

	w := f.asBoundToken(project, project)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "first database") {
		t.Fatalf("second database with a bound token: %d %s, want 403 naming the first database", w.Code, w.Body)
	}
	if n, _ := f.projects.DatabasesInProject(context.Background(), project); n != 1 {
		t.Fatalf("the project holds %d databases, want still 1", n)
	}
}

func TestABoundDeveloperCannotAddTheFirstDatabase(t *testing.T) {
	f := newContainerAddFixture(t, domain.OrgRoleDeveloper)
	project := f.emptyProject(t)

	if w := f.asBoundToken(project, project); w.Code != http.StatusForbidden {
		t.Fatalf("developer with a bound token: %d %s, want 403", w.Code, w.Body)
	}
	if n, _ := f.projects.DatabasesInProject(context.Background(), project); n != 0 {
		t.Fatalf("a refused add left %d databases", n)
	}
}

// A project Studio makes holds a database-less placeholder row; the page's token fills it, and it is the first database.
func TestABoundTokenAddsTheFirstDatabaseOfAProjectStudioMade(t *testing.T) {
	f := newContainerAddFixture(t, domain.OrgRoleAdmin)
	*f.mirror = true
	made, err := f.adder.CreateBareProject(context.Background(), containerOrg, containerUser, "Shop")
	if err != nil {
		t.Fatal(err)
	}
	container, err := f.projects.ProjectForDatabase(context.Background(), made.ProjectID)
	if err != nil || container == nil {
		t.Fatalf("the project made like Studio has no container: %v", err)
	}

	w := f.asBoundToken(container.ID, container.ID)
	if w.Code != http.StatusOK {
		t.Fatalf("first database of a project Studio made, with its token: %d %s", w.Code, w.Body)
	}
	if again := f.asBoundToken(container.ID, container.ID); again.Code != http.StatusForbidden {
		t.Fatalf("a second one: %d %s, want 403", again.Code, again.Body)
	}
}

// Two adds at the same moment on an empty project: the store lets exactly one in.
func TestTwoBoundAddsAtOnceGiveOneDatabase(t *testing.T) {
	f := newContainerAddFixture(t, domain.OrgRoleAdmin)
	project := f.emptyProject(t)
	codes := make([]int, 2)
	var wg sync.WaitGroup
	for i, name := range []string{"alpha", "beta"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i] = f.asBoundTokenWith(project, project, `{"projectName":"`+name+`","databaseType":"POSTGRESQL","postgresVersion":"17"}`).Code
		}()
	}
	wg.Wait()
	ok, refused := 0, 0
	for _, code := range codes {
		switch code {
		case http.StatusOK:
			ok++
		case http.StatusForbidden, http.StatusConflict, http.StatusServiceUnavailable:
			refused++
		}
	}
	if n, _ := f.projects.DatabasesInProject(context.Background(), project); n != 1 || ok != 1 || refused != 1 {
		t.Fatalf("codes %v: %d databases, want one added and one refused", codes, n)
	}
}

// placeholderBesideADatabase is a project Studio made whose first build failed after a second database was added:
// the placeholder is back, and the project still holds a database.
func placeholderBesideADatabase(t *testing.T) (f *containerAddFixture, placeholder, container string) {
	t.Helper()
	f = newContainerAddFixture(t, domain.OrgRoleAdmin)
	*f.mirror = true
	made, err := f.adder.CreateBareProject(context.Background(), containerOrg, containerUser, "Shop")
	if err != nil {
		t.Fatal(err)
	}
	project, err := f.projects.ProjectForDatabase(context.Background(), made.ProjectID)
	if err != nil || project == nil {
		t.Fatalf("the project made like Studio has no container: %v", err)
	}
	if w := f.post(project.ID, addPostgresBody, "respond-async"); w.Code != http.StatusAccepted || len(f.builds) != 1 {
		t.Fatalf("first database without waiting: %d %s", w.Code, w.Body)
	}
	// The Postgres store reads the placeholder from its row, which is being built now; the fake is told so.
	f.projects.Hold(made.ProjectID, project.ID, false)
	if w := f.post(project.ID, `{"projectName":"beta","databaseType":"POSTGRESQL","postgresVersion":"17"}`, ""); w.Code != http.StatusOK {
		t.Fatalf("a second, named database meanwhile: %d %s", w.Code, w.Body)
	}
	f.mock.CRDError = errors.New("the cluster refused it")
	f.builds[0]()
	f.mock.CRDError = nil
	f.projects.Hold(made.ProjectID, project.ID, true)
	if row, _ := f.store.FindByProjectID(made.ProjectID); row == nil || !row.NoDatabase || row.Status != string(domain.StatusActive) {
		t.Fatalf("after the failed first build the placeholder is %+v, want it back", row)
	}
	return f, made.ProjectID, project.ID
}

// The placeholder is back beside a database, so a token limited to the project adds no other.
func TestABoundTokenCannotRefillAPlaceholderBesideADatabase(t *testing.T) {
	f, placeholder, container := placeholderBesideADatabase(t)

	w := f.asBoundToken(container, container)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "first database") {
		t.Fatalf("a bound token beside a database: %d %s, want 403 naming the first database", w.Code, w.Body)
	}
	if row, _ := f.store.FindByProjectID(placeholder); row == nil || !row.NoDatabase {
		t.Fatalf("a refused add filled the placeholder: %+v", row)
	}
}

// The same through the placeholder's own database id, on the route that gives a project made without one its database.
func TestABoundTokenCannotFillAPlaceholderBesideADatabaseByItsDatabaseID(t *testing.T) {
	f, placeholder, _ := placeholderBesideADatabase(t)
	f.router.Post("/api/provision/{projectId}/database", f.adder.AddDatabase)

	for _, prefer := range []string{"", "respond-async"} {
		if w := f.byDatabaseID(placeholder, prefer); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "first database") {
			t.Fatalf("a token bound to the placeholder, prefer %q: %d %s, want 403 naming the first database", prefer, w.Code, w.Body)
		}
	}
	if row, _ := f.store.FindByProjectID(placeholder); row == nil || !row.NoDatabase || len(f.builds) != 1 {
		t.Fatalf("a refused add filled the placeholder: %+v, %d builds", row, len(f.builds))
	}
}

// byDatabaseID posts the add with a token bound to the database id the path names.
func (f *containerAddFixture) byDatabaseID(database, prefer string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/provision/"+database+"/database", strings.NewReader(addPostgresBody))
	if prefer != "" {
		req.Header.Set("Prefer", prefer)
	}
	ctx := auth.SetUser(req.Context(), &domain.User{ID: containerUser, Role: "user"})
	ctx = auth.SetToken(ctx, &domain.AccessToken{UserID: containerUser, ProjectID: database, Scopes: "read,write"})
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, req.WithContext(ctx))
	return w
}

// A placeholder alone is the project's first database: a token bound to it still fills it by its database id.
func TestABoundTokenFillsALonePlaceholderByItsDatabaseID(t *testing.T) {
	f := newContainerAddFixture(t, domain.OrgRoleAdmin)
	*f.mirror = true
	made, err := f.adder.CreateBareProject(context.Background(), containerOrg, containerUser, "Shop")
	if err != nil {
		t.Fatal(err)
	}
	f.router.Post("/api/provision/{projectId}/database", f.adder.AddDatabase)

	if w := f.byDatabaseID(made.ProjectID, ""); w.Code != http.StatusOK {
		t.Fatalf("the first database by the placeholder's id: %d %s", w.Code, w.Body)
	}
	if row, _ := f.store.FindByProjectID(made.ProjectID); row == nil || row.NoDatabase {
		t.Fatalf("the placeholder after the add: %+v, want its database", row)
	}
}
