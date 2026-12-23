package k8s

import (
	"context"
	"strings"
	"testing"
)

const rawPodName = "app-bad-path-7dd7dc7599-scxt8"

// A customer tells the copies of an app apart without reading what the cluster calls them (EXC-1070).
func TestAppLogLinesNameTheCopyNotThePod(t *testing.T) {
	lines, err := parseAppLogLines(rawPodName, strings.NewReader("2026-10-01T00:00:00Z starting\n"), nil)
	if err != nil || len(lines) != 1 || lines[0].Pod != "copy-scxt8" {
		t.Fatalf("lines = %+v, %v", lines, err)
	}
	if got := prefixedLines(rawPodName, "starting container\n"); len(got) != 1 || got[0] != "copy-scxt8: starting container" {
		t.Fatalf("report lines = %v", got)
	}
}

func TestDeployLogTailDoesNotNameThePod(t *testing.T) {
	c := newFakeClient()
	seedRollout(t, c, false)
	tail, err := c.DeployLogTail(context.Background(), testNamespace, "app-01H", "app-web", "new", 20)
	if err != nil || strings.Contains(tail, "web-new") || !strings.HasPrefix(tail, "copy-new: ") {
		t.Fatalf("tail = %q, %v", tail, err)
	}
}
