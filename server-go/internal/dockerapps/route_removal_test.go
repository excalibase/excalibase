package dockerapps

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The edge reads every *.caddy file it listed, and stops watching for good when one of them is gone by then
// (EXC-1410). A route is therefore emptied, never removed.
func TestARouteThatEndsIsEmptiedNotRemoved(t *testing.T) {
	ends := map[string]func(*Runtime) error{
		"the app is deleted": func(r *Runtime) error { return r.removeRecord(testProject, "app-01") },
		"the app is withdrawn": func(r *Runtime) error {
			return r.updateRecord(testProject, "app-01", func(record *appRecord) error {
				record.Withdrawn = true
				return nil
			})
		},
	}
	for name, end := range ends {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, nil)
			path := filepath.Join(h.dir, testProject+".app-01.caddy")
			if err := h.rt.updateRecord(testProject, "app-01", routedRecord); err != nil {
				t.Fatal(err)
			}
			endsEmpty(t, h.rt, end, path)
			endsEmpty(t, h.rt, end, path) // and again
		})
	}
}

func endsEmpty(t *testing.T, rt *Runtime, end func(*Runtime) error, path string) {
	t.Helper()
	if err := end(rt); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != "# ended\n" {
		t.Fatalf("want the ended route's comment line, got %q (%v)", raw, err)
	}
}

func TestAnAppThatNeverHadARouteGetsNoFile(t *testing.T) {
	h := newHarness(t, nil)
	if err := h.rt.removeRecord(testProject, "app-01"); err != nil {
		t.Fatal(err)
	}
	if left, err := filepath.Glob(filepath.Join(h.dir, "*.caddy")); err != nil || len(left) != 0 {
		t.Fatalf("files %v (%v)", left, err)
	}
}

func TestARouteThatCannotBeEmptiedIsReported(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes to a read-only directory")
	}
	h := newHarness(t, nil)
	if err := h.rt.updateRecord(testProject, "app-01", routedRecord); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(h.dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(h.dir, 0o700) })
	path := filepath.Join(h.dir, testProject+".app-01.caddy")
	if err := os.Chmod(path, 0o400); err != nil {
		t.Fatal(err)
	}
	// Removing the record fails here too, so only the route's name shows that its own failure is told.
	if err := h.rt.removeRecord(testProject, "app-01"); err == nil || !strings.Contains(err.Error(), ".app-01.caddy") {
		t.Fatalf("a route that stayed was not reported: %v", err)
	}
}

func routedRecord(record *appRecord) error {
	record.AppName, record.Port, record.Host, record.Withdrawn = "web", 8080, "web.apps.example.com", false
	record.Serving = []string{"excalibase-app-0123456789ab-01234567-0"}
	return nil
}
