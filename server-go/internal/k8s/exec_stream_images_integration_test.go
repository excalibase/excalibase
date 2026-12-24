//go:build integration

package k8s_test

import (
	"bytes"
	"context"
	"io"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// olderImages are database images existing projects still run after the catalogues moved on.
var olderImages = []string{
	"ghcr.io/cloudnative-pg/postgresql:16.4@sha256:99be063781d171d3971089b49c992706bdab9ccbd2b57cdf126c7542773aedfe",
	imagepull.Mirrored("docker.io/pgvector/pgvector:1.0.0-pg16@sha256:e6d8e5e37ceb25639628e11ca011b90ff6f2b7beb9c2698b2575f3b0038a4c30"),
	imagepull.Mirrored(testimages.Busybox136),
}

// streamImages is every image a command's output is streamed out of: the database containers (file and dump
// reads) and the tools image of the build collect step and the disk job.
func streamImages() []string {
	images := append([]string{imagepull.Mirrored(config.DefaultSiteBuildPrepareImage)}, olderImages...)
	for _, entry := range config.PostgresCatalogEntries() {
		images = append(images, entry.Image)
	}
	for _, entry := range config.MySQLCatalogEntries() {
		images = append(images, entry.Image)
	}
	images = slices.DeleteFunc(images, func(image string) bool { return image == "" })
	slices.Sort(images)
	return slices.Compact(images)
}

const (
	checkToken = "exstream-check"
	checkSize  = 3 << 20
)

// An image without sh, tee, wc, cat, timeout or /dev/fd fails here, not under a customer's backup.
func TestTheStreamWrapperRunsInEveryImageWeStreamFrom(t *testing.T) {
	for _, image := range streamImages() {
		t.Run(image, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			if out, err := exec.CommandContext(ctx, "docker", "pull", "-q", image).CombinedOutput(); err != nil {
				t.Fatalf("pull: %v: %s", err, out)
			}
			// As a user that owns nothing, too: the database containers do not run as root.
			for _, id := range []string{"0", "26"} {
				checkWrapperIn(t, ctx, image, id+":"+id)
			}
		})
	}
}

// checkWrapperIn runs the wrapper in the image: all bytes, the exit code, the report, and the process still
// there once everything is read, until its stdin is closed.
func checkWrapperIn(t *testing.T, ctx context.Context, image, user string) {
	t.Helper()
	cmd := exec.CommandContext(ctx, "docker", "run", "--rm", "-i", "--network=none", "--user", user, "--entrypoint", "sh", image,
		"-c", k8s.StreamScriptForTest, "exstream", checkToken, "60", "sh", "-c", "head -c 3145728 /dev/zero; exit 7")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	read, err := io.CopyN(io.Discard, stdout, checkSize)
	time.Sleep(time.Second)
	_, held := stdin.Write([]byte("x"))
	_ = stdin.Close()
	waitErr := cmd.Wait()
	if err != nil || held != nil || read != checkSize || waitErr == nil || !strings.Contains(waitErr.Error(), "exit status 7") {
		t.Fatalf("user %s: read %d (%v), held %v, exit %v, stderr %q", user, read, err, held, waitErr, stderr.String())
	}
	for _, want := range []string{checkToken + " ", "rc=7", "tee=0", "out=3145728"} {
		if !strings.Contains(stderr.String(), want) {
			t.Fatalf("user %s: the report lacks %q: %q", user, want, stderr.String())
		}
	}
}
