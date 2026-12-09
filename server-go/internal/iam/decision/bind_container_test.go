package decision

import (
	"context"
	"errors"
	"net/http"
	"testing"
)

func TestBindContainerReportsAStoreThatCannotAnswer(t *testing.T) {
	path := "/api/orgs/" + testOrg + "/projects/" + testProject + "/members/"
	match := matchOf(t, http.MethodGet, path)
	resource := resolveOf(t, newDirectory(), http.MethodGet, path)
	for name, project := range map[string]string{"a container id": testProject, "a database key": firstKey} {
		t.Run(name, func(t *testing.T) {
			dir := newDirectory()
			dir.failWith = errors.New("platform database down")
			_, err := BindContainer(context.Background(), dir, boundTo(project, ""), match.Row, resource)
			if err == nil {
				t.Fatal("a failed read of the bound project was swallowed")
			}
		})
	}
}

func TestBindContainerTreatsAMissingProjectAsNoContainer(t *testing.T) {
	path := "/api/orgs/" + testOrg + "/projects/" + testProject + "/members/"
	match := matchOf(t, http.MethodGet, path)
	resource := resolveOf(t, newDirectory(), http.MethodGet, path)
	caller, err := BindContainer(context.Background(), newDirectory(), boundTo("prj-zzzzzzzzzzzz", ""), match.Row, resource)
	if err != nil || caller.BoundContainerID != "" {
		t.Fatalf("a project that does not exist: container %q, err %v", caller.BoundContainerID, err)
	}
}
