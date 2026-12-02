package main

import (
	"context"
	"errors"
	"github.com/excalibase/provisioning-poc/internal/config"
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

func TestContainerRoutesAreMountedOnlyWithTheirFeature(t *testing.T) {
	store := fakestore.NewProjects()
	off := flaggedContainers{flags: features.NewStatic(), inner: store}
	if _, err := off.FindProject(context.Background(), "prj-aaaaaaaaaaaa"); !errors.Is(err, storage.ErrContainerNotFound) {
		t.Fatalf("off: %v, want not found", err)
	}
	on := flaggedContainers{flags: features.NewStatic(features.ProjectContainers), inner: store}
	if _, err := on.FindProject(context.Background(), "prj-aaaaaaaaaaaa"); !errors.Is(err, storage.ErrContainerNotFound) {
		t.Fatalf("on, no such container: %v", err)
	}
	if got := containerAccessOptions(&handlerDeps{}); got != nil {
		t.Fatalf("no store, no option: %v", got)
	}
}

func TestContainerApiAnswersAsUnmountedWhileOff(t *testing.T) {
	router, who, _ := buildMatrixWith(t, config.AppConfig{DeploymentMode: "selfhosted"}, func(deps *handlerDeps) {
		deps.features = features.NewStatic()
	})
	for _, call := range []struct{ method, path string }{
		{http.MethodGet, "/api/projects"},
		{http.MethodPost, "/api/projects"},
		{http.MethodGet, "/api/projects/" + matrixProjectA + "/services"},
		{http.MethodDelete, "/api/projects/" + matrixProjectA},
	} {
		if code := matrixRequest(router, call.method, call.path, who[callerDeveloper]); code != http.StatusNotFound {
			t.Errorf("%s %s: %d, want 404 while the feature is off", call.method, call.path, code)
		}
	}
}
