package dockerapps

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// fullDisk makes every new route file fail as on a disk with no room: op "write" for no bytes, "open" for no files.
func fullDisk(rt *Runtime, op string) {
	rt.writeRoute = func(path string, _ []byte) error { return &fs.PathError{Op: op, Path: path, Err: syscall.ENOSPC} }
}

var noRoom = map[string]string{"no room for bytes": "write", "no room for files": "open"}

var deletions = map[string]func(*Runtime) error{
	"app delete": func(r *Runtime) error { return r.removeRecord(testProject, "app-01") },
	"project teardown": func(r *Runtime) error {
		return r.TeardownProject(context.Background(), testProject, testDB)
	},
}

func routedApp(t *testing.T) (h *harness, route, record string) {
	t.Helper()
	h = newHarness(t, nil)
	if err := h.rt.updateRecord(testProject, "app-01", routedRecord); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(h.dir, testProject+".app-01")
	return h, base + ".caddy", base + ".json"
}

func wantRoute(t *testing.T, path, content string) {
	t.Helper()
	if raw, err := os.ReadFile(path); err != nil || string(raw) != content {
		t.Fatalf("want the route file to hold %q, got %q (%v)", content, raw, err)
	}
}

func wantGone(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s is still there (%v)", filepath.Base(path), err)
	}
}

// A full disk must not keep a deleted app's route live: the old file is truncated, which needs no room.
func TestADeleteOnAFullDiskStillEndsTheRoute(t *testing.T) {
	for room, op := range noRoom {
		for way, end := range deletions {
			t.Run(room+"/"+way, func(t *testing.T) {
				h, route, record := routedApp(t)
				fullDisk(h.rt, op)
				for range 2 { // and again
					if err := end(h.rt); err != nil {
						t.Fatal(err)
					}
					wantRoute(t, route, "")
					wantGone(t, record)
				}
			})
		}
	}
}

// wantARefusedEnd: neither the write nor the truncation ended the route, both are told, and the record stays.
func wantARefusedEnd(t *testing.T, err error, record string) {
	t.Helper()
	if !errors.Is(err, syscall.ENOSPC) || !errors.Is(err, os.ErrPermission) {
		t.Fatalf("want both the failed write and the failed truncation, got %v", err)
	}
	if _, err := os.Stat(record); err != nil {
		t.Fatalf("the record of a live route is gone: %v", err)
	}
}

// The record is what repairs a route and keeps its host from a second app, so it stays while the route does.
func TestTheRecordStaysUntilTheRouteHasEnded(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes to a read-only file")
	}
	for way, end := range deletions {
		t.Run(way, func(t *testing.T) {
			h, route, record := routedApp(t)
			fullDisk(h.rt, "open")
			if err := os.Chmod(route, 0o400); err != nil {
				t.Fatal(err)
			}
			wantARefusedEnd(t, end(h.rt), record)
			if err := os.Chmod(route, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := end(h.rt); err != nil { // the second try, the disk still full
				t.Fatal(err)
			}
			wantRoute(t, route, "")
			wantGone(t, record)
		})
	}
}

// Truncating an ended route again would swap its comment line for an empty file, which the edge warns about.
func TestAnEndedRouteIsLeftAloneOnAFullDisk(t *testing.T) {
	h, route, _ := routedApp(t)
	if err := h.rt.removeRecord(testProject, "app-01"); err != nil {
		t.Fatal(err)
	}
	fullDisk(h.rt, "write")
	if err := h.rt.removeRecord(testProject, "app-01"); err != nil {
		t.Fatal(err)
	}
	wantRoute(t, route, "# ended\n")
}

func TestARestartWritesTheCommentLineIntoATruncatedRoute(t *testing.T) {
	h, route, _ := routedApp(t)
	fullDisk(h.rt, "write")
	if err := h.rt.removeRecord(testProject, "app-01"); err != nil {
		t.Fatal(err)
	}
	if err := h.rt.RewriteRoutes(); err != nil { // restarted while still full
		t.Fatal(err)
	}
	wantRoute(t, route, "")
	h.rt.writeRoute = writeAtomically
	if err := h.rt.RewriteRoutes(); err != nil {
		t.Fatal(err)
	}
	wantRoute(t, route, "# ended\n")
}
