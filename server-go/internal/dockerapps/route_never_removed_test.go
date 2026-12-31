package dockerapps

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// EXC-1410: a route file the edge has listed must still be there when it reads it, so a route is ended (endRoute), never removed.
func TestNoRouteFileIsRemoved(t *testing.T) {
	removal := regexp.MustCompile(`(?i)(os\.Remove(All)?|removeIfPresent|os\.Rename)\([^\n]*(caddy|route)`)
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no source read: %v", err)
	}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		body, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if found := removal.Find(body); found != nil {
			t.Errorf("%s: %s: end the route instead (endRoute)", file, found)
		}
	}
}
