package config

import (
	"os"
	"strings"
	"testing"
)

// osPatchWorkflow rebuilds the pinned images with Debian security fixes
// (EXC-1053). It runs on pull requests, where it must only build and scan.
const osPatchWorkflow = "../../../.github/workflows/postgres-image-os-patch.yml"
const osPatchDockerfile = "../../../charts/excalibase-postgres/Dockerfile.os-patch"

func readFileOrFail(t *testing.T, path string) string {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(body)
}

// A pull request must never push an image or see the registry credentials.
func TestOsPatchWorkflowPushesOnlyWhenAskedOnDispatch(t *testing.T) {
	workflow := readFileOrFail(t, osPatchWorkflow)

	if !strings.Contains(workflow, "pull_request:") || !strings.Contains(workflow, "workflow_dispatch:") {
		t.Fatal("the workflow must run on pull requests (scan only) and on dispatch (publish)")
	}
	if strings.Count(workflow, "push: true") != 1 {
		t.Fatalf("exactly one step may push, found %d", strings.Count(workflow, "push: true"))
	}
	// The push step, the login and the digest check all hang on the same guard.
	guard := "github.event_name == 'workflow_dispatch' && inputs.publish"
	for _, step := range []string{"Docker Hub login", "Publish the patched image"} {
		at := strings.Index(workflow, "- name: "+step)
		if at < 0 {
			t.Fatalf("step %q is missing", step)
		}
		next := strings.Index(workflow[at+1:], "\n      - ")
		block := workflow[at:]
		if next >= 0 {
			block = workflow[at : at+1+next]
		}
		if !strings.Contains(block, guard) {
			t.Errorf("step %q is not guarded by %q", step, guard)
		}
	}
	if !strings.Contains(workflow, "tags: "+postgresImageRepository+":") {
		t.Errorf("the workflow does not push %s", postgresImageRepository)
	}
}

// The layer starts from the image the catalogue pins, and puts the CNPG user back.
func TestOsPatchDockerfileHoldsEveryPgdgPackageAndDropsRoot(t *testing.T) {
	dockerfile := readFileOrFail(t, osPatchDockerfile)

	for _, want := range []string{"FROM ${IMAGE}", "apt-mark hold", "grep 'pgdg'", "USER 26"} {
		if !strings.Contains(dockerfile, want) {
			t.Errorf("Dockerfile.os-patch lacks %q", want)
		}
	}
	if strings.Contains(dockerfile, "dist-upgrade") {
		t.Error("dist-upgrade can remove packages; the layer must use upgrade")
	}
}
