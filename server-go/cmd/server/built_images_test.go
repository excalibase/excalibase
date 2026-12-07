package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/appregistry"
	"github.com/excalibase/provisioning-poc/internal/testutil/appregistrytest"
)

func TestBuiltImagesAreWiredOnlyWhereTheRegistryIssuesAndAppsRunOnTheHost(t *testing.T) {
	internal := appregistrytest.New(t)
	client, err := internal.Client("http://app-registry:5000")
	if err != nil {
		t.Fatal(err)
	}
	guard, err := appregistry.NewInternal(appregistrytest.Host, nil)
	if err != nil {
		t.Fatal(err)
	}
	parts := appRegistryParts{client: client}
	if wireBuiltImages(nil, internal, parts) {
		t.Error("wired with no single-host runtime")
	}
	if wireBuiltImages(runtimeMounting(t, false), internal, appRegistryParts{}) {
		t.Error("wired with no registry client")
	}
	if wireBuiltImages(runtimeMounting(t, false), guard, parts) {
		t.Error("wired where the registry only guards")
	}
	if !wireBuiltImages(runtimeMounting(t, false), internal, parts) {
		t.Error("not wired where builds push and apps run on the host")
	}
	body, err := readWiringSource()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "appRegistryPartsAt(cfg, sqlStore, store, internalRegistry, a.singleHostApps)") {
		t.Error("the boot never wires built images into the single host's runtime")
	}
}

func TestBuiltImageSourceReadsOnlyTheProjectsOwnImageByDigest(t *testing.T) {
	var asked atomic.Int32
	zot := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(zot.Close)
	internal := appregistrytest.New(t)
	client, err := internal.Client(zot.URL)
	if err != nil {
		t.Fatal(err)
	}
	source := builtImageSource{internal: internal, client: client, platform: "linux/amd64"}
	digest := "sha256:" + strings.Repeat("a", 64)
	for _, image := range []string{
		appregistrytest.Host + "/proj-b/web@" + digest,
		appregistrytest.Host + "/proj-a/web:latest",
		"ghcr.io/proj-a/web@" + digest,
	} {
		if _, err := source.Open(context.Background(), "proj-a", image); err == nil {
			t.Errorf("%s opened for proj-a", image)
		}
	}
	if asked.Load() != 0 {
		t.Fatal("the registry was asked for an image that is not proj-a's by digest")
	}
	if _, err := source.Open(context.Background(), "proj-a", appregistrytest.Host+"/proj-a/web@"+digest); err == nil || asked.Load() == 0 {
		t.Errorf("the project's own image was not read from the registry: %v", err)
	}
}
