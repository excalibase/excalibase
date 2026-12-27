//go:build integration

package service

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/client"
	"github.com/moby/moby/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
)

// EXC-1260 on the image projects run: the replay, look and stop scripts as they are, in one mysqld container.
//
// Run: go test -tags=integration ./internal/service/ -run TestMySQLReplayWatchOnARealServer -v

const watchedServer = `set -e
mkdir -p /mysql-credentials
printf '[client]\nuser=root\nsocket=/tmp/m.sock\n' > ` + provisioner.MOCOAdminDefaultsFile + `
[ -d /data/mysql ] || mysqld --initialize-insecure --user=root --datadir=/data
exec mysqld --user=root --datadir=/data --socket=/tmp/m.sock --log-bin=/data/binlog --gtid-mode=ON --enforce-gtid-consistency --max-allowed-packet=1G`

// containerPod execs into the container as the platform execs into the primary pod.
type containerPod struct {
	*DockerStreamer
	id     string
	daemon *client.Client
}

func (p containerPod) StreamExecInPod(ctx context.Context, _, _, _ string, cmd []string, stdin io.Reader, stdout io.Writer) error {
	return p.StreamExecInput(ctx, p.id, cmd, stdin, stdout)
}

func (p containerPod) sql(ctx context.Context, t *testing.T, statements string) string {
	t.Helper()
	var out bytes.Buffer
	cmd := []string{"mysql", "--defaults-extra-file=" + provisioner.MOCOAdminDefaultsFile, "--batch", "--skip-column-names", "-e", statements}
	if err := p.StreamExec(ctx, p.id, cmd, &out); err != nil {
		t.Fatalf("%s: %v", statements, err)
	}
	return strings.TrimSpace(out.String())
}

func startWatchedServer(ctx context.Context, t *testing.T, flags ...string) containerPod {
	t.Helper()
	image, err := config.MySQLImage(config.DefaultMySQLVersion())
	if err != nil {
		t.Fatal(err)
	}
	if err := imagepull.EnsureLocal(ctx, image); err != nil {
		t.Fatalf("pull %s: %v", image, err)
	}
	server, err := containerstart.Start(ctx, func() (testcontainers.Container, error) {
		return testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{Started: true, ContainerRequest: testcontainers.ContainerRequest{
			Image: image, Entrypoint: []string{"bash", "-c", strings.Join(append([]string{watchedServer}, flags...), " ")},
			ConfigModifier: func(c *container.Config) { c.User = "0" },
			WaitingFor:     wait.ForLog("port: 3306").WithStartupTimeout(5 * time.Minute),
		}})
	}, containerstart.Terminate[testcontainers.Container])
	testcontainers.CleanupContainer(t, server)
	if err != nil {
		t.Fatalf("start mysqld: %v", err)
	}
	docker, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return containerPod{DockerStreamer: NewDockerStreamer(docker.RawClient()), id: server.GetContainerID(), daemon: docker.RawClient()}
}

// recordedChange writes rows of 1 KiB, keeps the binlog of it and leaves the server as before it.
func recordedChange(ctx context.Context, t *testing.T, pod containerPod, doublings int) []byte {
	t.Helper()
	statements := []string{"CREATE TABLE app.big (id INT AUTO_INCREMENT PRIMARY KEY, body VARCHAR(1000))",
		"INSERT INTO app.big (body) VALUES (REPEAT('a', 1000))"}
	for range doublings {
		statements = append(statements, "INSERT INTO app.big (body) SELECT body FROM app.big")
	}
	return recorded(ctx, t, pod, statements)
}

// slowChange is transactions that each take two seconds again when they are replayed, however fast the machine.
func slowChange(ctx context.Context, t *testing.T, pod containerPod, transactions int) []byte {
	t.Helper()
	statements := []string{"CREATE TABLE app.slow (waited INT)", "SET SESSION binlog_format = 'STATEMENT'"}
	for range transactions {
		statements = append(statements, "INSERT INTO app.slow SELECT SLEEP(2)")
	}
	return recorded(ctx, t, pod, statements)
}

func recorded(ctx context.Context, t *testing.T, pod containerPod, statements []string) []byte {
	t.Helper()
	pod.sql(ctx, t, "DROP DATABASE IF EXISTS app; RESET BINARY LOGS AND GTIDS")
	// The change gets transaction ids far from those this same server gives what is written beside its replay,
	// as a source's ids differ from a restored server's own.
	pod.sql(ctx, t, "SET @@GLOBAL.gtid_purged = CONCAT(@@server_uuid, ':1-1000000')")
	pod.sql(ctx, t, "CREATE DATABASE app")
	pod.sql(ctx, t, strings.Join(statements, "; "))
	pod.sql(ctx, t, "FLUSH BINARY LOGS")
	var packed bytes.Buffer
	zip := gzip.NewWriter(&packed)
	if err := pod.StreamExec(ctx, pod.id, []string{"cat", "/data/binlog.000001"}, zip); err != nil {
		t.Fatal(err)
	}
	if err := zip.Close(); err != nil {
		t.Fatal(err)
	}
	pod.sql(ctx, t, "DROP DATABASE app; RESET BINARY LOGS AND GTIDS")
	return tarOfBinlog(t, packed.Bytes())
}

// tailArchive is the archive of one shipped binlog holding log.
func tailArchive(t *testing.T, log []byte) []byte {
	t.Helper()
	var packed bytes.Buffer
	zip := gzip.NewWriter(&packed)
	if _, err := zip.Write(log); err != nil {
		t.Fatal(err)
	}
	if err := zip.Close(); err != nil {
		t.Fatal(err)
	}
	return tarOfBinlog(t, packed.Bytes())
}

func tarOfBinlog(t *testing.T, packed []byte) []byte {
	t.Helper()
	var archive bytes.Buffer
	files := tar.NewWriter(&archive)
	if err := files.WriteHeader(&tar.Header{Name: "binlog.000001.gz", Mode: 0o600, Size: int64(len(packed))}); err != nil {
		t.Fatal(err)
	}
	if _, err := files.Write(packed); err != nil {
		t.Fatal(err)
	}
	if err := files.Close(); err != nil {
		t.Fatal(err)
	}
	return archive.Bytes()
}

// replayWatched replays archive as replayTail does, over a stream that never reports its end.
func replayWatched(ctx context.Context, t *testing.T, pod containerPod, archive []byte, stall time.Duration) error {
	t.Helper()
	return replayOpened(ctx, t, pod, archive, stall, "")
}

// replayOpened is replayWatched for a server the platform opened, having found its scheduler as events.
func replayOpened(ctx context.Context, t *testing.T, pod containerPod, archive []byte, stall time.Duration, events string) error {
	t.Helper()
	adapter := &MySQLBackupAdapter{streamer: pod, replayLookEvery: 500 * time.Millisecond, replayStallLimit: stall}
	run, err := newMySQLReplayRun()
	if err != nil {
		t.Fatal(err)
	}
	tail := &mysqlTail{stopAt: time.Now().Add(time.Hour), files: []StoredObject{{Key: "k/binlog.000001.gz"}}, events: events}
	execCtx, giveUp := context.WithCancel(ctx)
	stream := &replayExec{done: make(chan struct{})}
	finished := make(chan error, 1)
	go func() {
		cmd := mysqlReplayCommand("bash", run, mysqlReplayScript(tail))
		finished <- pod.StreamExecInPod(execCtx, "", "", "", cmd, bytes.NewReader(archive), io.Discard)
		<-execCtx.Done()
		close(stream.done)
	}()
	began := time.Now()
	err = adapter.followReplay(ctx, replayWatch{run: run, events: events}, stream)
	t.Logf("followed for %s: %v", time.Since(began).Round(100*time.Millisecond), err)
	giveUp()
	<-stream.done
	t.Logf("the exec itself ended with: %v", <-finished)
	return err
}

// replayProcesses counts the replay's own processes left in the container.
func replayProcesses(ctx context.Context, t *testing.T, pod containerPod) string {
	t.Helper()
	var out bytes.Buffer
	count := `n=0; for p in /proc/[0-9]*; do case "$(tr '\0' ' ' < $p/cmdline 2>/dev/null)" in mysqlbinlog*|'mysql '*) n=$((n+1));; esac; done; echo $n`
	if err := pod.StreamExec(ctx, pod.id, []string{"sh", "-c", count}, &out); err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(out.String())
}

func TestMySQLReplayWatchOnARealServer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	pod := startWatchedServer(ctx, t)
	for _, proof := range []struct {
		name  string
		prove func(context.Context, *testing.T, containerPod)
	}{
		{"looking does not itself count as movement", lookingIsNotMovement},
		{"success is read from the script while the stream stays open", successWhileTheStreamStaysOpen},
		{"a replay that moves for longer than the stall limit is not cut", aMovingReplayIsNotCut},
		{"a script that fails is a failure", aFailedScriptIsAFailure},
		{"a replay that hangs on a lock is stopped", aHungReplayIsStopped},
	} {
		t.Run(proof.name, func(t *testing.T) { proof.prove(ctx, t, pod) })
	}
}

func lookingIsNotMovement(ctx context.Context, t *testing.T, pod containerPod) {
	const serverMoved = `while read -r name bytes; do case $name in rchar:|wchar:) n=$((${n:-0} + bytes));; esac; done < /proc/$(pgrep_mysqld)/io; echo $n`
	script := `pgrep_mysqld() { for p in /proc/[0-9]*; do [ "$(cat $p/comm 2>/dev/null)" = mysqld ] && echo ${p#/proc/} && return; done; }; ` + serverMoved
	moved := func() int {
		var out bytes.Buffer
		if err := pod.StreamExec(ctx, pod.id, []string{"sh", "-c", script}, &out); err != nil {
			t.Fatal(err)
		}
		n, err := strconv.Atoi(strings.TrimSpace(out.String()))
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := moved()
	for range 40 {
		if err := pod.StreamExec(ctx, pod.id, mysqlReplayCommand("sh", "replay-none", mysqlReplayLookScript), io.Discard); err != nil {
			t.Fatal(err)
		}
		pod.sql(ctx, t, "SHOW GLOBAL STATUS; SELECT @@GLOBAL.gtid_executed")
	}
	perLook := (moved() - before) / 40
	t.Logf("an idle server moved %d bytes per look", perLook)
	// Within one stall limit come the looks and, at most three execs each, the purges beside the replay: together
	// they must stay well within one 64 MiB step of the server's process.
	if perLook*int(mysqlReplayStallLimit/mysqlReplayLookEvery+3*mysqlReplayStallLimit/mysqlReplayPurgeEvery) > 48<<20 {
		t.Fatalf("looking moves %d bytes a time", perLook)
	}
}

func successWhileTheStreamStaysOpen(ctx context.Context, t *testing.T, pod containerPod) {
	archive := recordedChange(ctx, t, pod, 8)
	if err := replayWatched(ctx, t, pod, archive, time.Minute); err != nil {
		t.Fatal(err)
	}
	if rows := pod.sql(ctx, t, "SELECT COUNT(*) FROM app.big"); rows != "256" {
		t.Fatalf("%s rows", rows)
	}
	pod.sql(ctx, t, "DROP DATABASE app")
}

func aMovingReplayIsNotCut(ctx context.Context, t *testing.T, pod containerPod) {
	archive := slowChange(ctx, t, pod, 20)
	began := time.Now()
	if err := replayWatched(ctx, t, pod, archive, 8*time.Second); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(began); took < 32*time.Second {
		t.Fatalf("the replay took only %s: it proves nothing about the limit", took)
	}
	if rows := pod.sql(ctx, t, "SELECT COUNT(*) FROM app.slow"); rows != "20" {
		t.Fatalf("%s rows", rows)
	}
	pod.sql(ctx, t, "DROP DATABASE app")
}

func aFailedScriptIsAFailure(ctx context.Context, t *testing.T, pod containerPod) {
	if err := replayWatched(ctx, t, pod, []byte("not an archive"), time.Minute); err == nil {
		t.Fatal("reported as replayed")
	}
}

func aHungReplayIsStopped(ctx context.Context, t *testing.T, pod containerPod) {
	archive := recordedChange(ctx, t, pod, 8)
	// The global read lock holds the replay's first statement while this session sleeps.
	lock := make(chan struct{})
	locked, unlock := context.WithCancel(ctx)
	go func() {
		defer close(lock)
		_ = pod.StreamExec(locked, pod.id, []string{"mysql", "--defaults-extra-file=" + provisioner.MOCOAdminDefaultsFile,
			"-e", "FLUSH TABLES WITH READ LOCK; SELECT SLEEP(40)"}, io.Discard)
	}()
	defer func() { unlock(); <-lock }()
	time.Sleep(2 * time.Second)

	err := replayWatched(ctx, t, pod, archive, 8*time.Second)

	if !errors.Is(err, ErrReplayStalled) {
		t.Fatalf("got %v", err)
	}
	time.Sleep(time.Second)
	if left := replayProcesses(ctx, t, pod); left != "1" {
		// The one left is the session holding the lock.
		t.Fatalf("%s replay processes are left", left)
	}
}
