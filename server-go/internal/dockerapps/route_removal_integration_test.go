//go:build integration

package dockerapps

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// EXC-1410 on the real edge: apps come and go while the edge watches the routes, and it still loads the next
// change. Removing a route file stopped its watcher within a minute of this.
func TestRealCaddyKeepsWatchingWhileRoutesEnd(t *testing.T) {
	h := newHarness(t, nil)
	config := "{\n\tauto_https off\n\tadmin off\n}\nimport /etc/caddy/*.caddy\n"
	if err := os.WriteFile(filepath.Join(h.dir, "Caddyfile"), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	// Other apps' routes: the more the edge reads, the longer a removed file has to be missed.
	for i := range 100 {
		site := fmt.Sprintf("http://other%d.test:18090 {\n\trespond \"x\"\n}\n", i)
		if err := writeAtomically(filepath.Join(h.dir, fmt.Sprintf("other%d.caddy", i)), []byte(site)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(h.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	edge := "excalibase-it-edge-" + shortHash(time.Now().String(), 8)
	run := func(args ...string) string {
		out, err := exec.Command("docker", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %s: %v: %s", strings.Join(args, " "), err, out)
		}
		return string(out)
	}
	run("run", "-d", "--name", edge, "-e", "EXCALIBASE_TLS=internal", "-v", h.dir+":/etc/caddy:z", imagepull.Mirrored(testimages.Caddy211),
		"caddy", "run", "--config", "/etc/caddy/Caddyfile", "--adapter", "caddyfile", "--watch")
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", edge).Run() })
	waitForLog(t, edge, "watching config file")

	endRoutesFor(t, h.rt, 90*time.Second)
	if logs := run("logs", edge); strings.Contains(logs, "unable to load latest config") {
		t.Fatalf("the edge stopped watching its routes: %s", logs[strings.Index(logs, "unable to load latest config"):][:200])
	}
	servesANewRoute(t, h.dir, edge)
	// The edge reads an ended route's file every second and warns each time about an empty one.
	if logs := run("logs", edge); strings.Contains(logs, "Import file is empty") {
		t.Fatalf("an ended route fills the edge's log: %d warnings", strings.Count(logs, "Import file is empty"))
	}
}

// endRoutesFor gives an app a route and ends it, over and over.
func endRoutesFor(t *testing.T, rt *Runtime, length time.Duration) {
	t.Helper()
	for end := time.Now().Add(length); time.Now().Before(end); {
		if err := rt.updateRecord(testProject, "app-01", routedRecord); err != nil {
			t.Fatal(err)
		}
		time.Sleep(37 * time.Millisecond)
		if err := rt.removeRecord(testProject, "app-01"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(53 * time.Millisecond)
	}
}

// servesANewRoute: a change made now is served, beside the ended route's file.
func servesANewRoute(t *testing.T, dir, edge string) {
	t.Helper()
	if err := writeAtomically(filepath.Join(dir, "last.caddy"), []byte("http://last.test:18090 {\n\trespond \"loaded\"\n}\n")); err != nil {
		t.Fatal(err)
	}
	var out []byte
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		out, _ = exec.Command("docker", "exec", edge, "wget", "-qO-", "--header", "Host: last.test", "http://127.0.0.1:18090/").CombinedOutput()
		if string(out) == "loaded" {
			return
		}
	}
	t.Fatalf("the edge never served the change made after the routes ended: %s", out)
}

func waitForLog(t *testing.T, container, line string) {
	t.Helper()
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		if out, _ := exec.Command("docker", "logs", container).CombinedOutput(); strings.Contains(string(out), line) {
			return
		}
	}
	t.Fatalf("%s never logged %q", container, line)
}
