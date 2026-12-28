//go:build integration

package service

import (
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"

	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-1260: a customer's events neither write into a database being replayed into, nor keep a replay that
// hangs looking as if it moved.
//
// Run: go test -tags=integration ./internal/service/ -run TestMySQLReplayEventsOnARealServer -v

// tickingEvent writes a row every second, as a customer's event would.
const tickingEvent = "CREATE DATABASE IF NOT EXISTS other; CREATE TABLE IF NOT EXISTS other.beat (at TIMESTAMP(6)); " +
	"CREATE EVENT other.tick ON SCHEDULE EVERY 1 SECOND DO INSERT INTO other.beat VALUES (NOW(6))"

func TestMySQLReplayEventsOnARealServer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	pod := startWatchedServer(ctx, t)
	for _, proof := range []struct {
		name  string
		prove func(context.Context, *testing.T, containerPod)
	}{
		{"nothing is written by an event while the replay runs", noEventWritesDuringAReplay},
		{"an event already running is ended", aRunningEventIsEnded},
		{"a failed replay leaves events as they were", eventsBackAfterAFailure},
		{"a scheduler that was off stays off", aSchedulerThatWasOffStaysOff},
		{"a replay that hangs is given up although an event writes", aHungReplayIsGivenUpBesideAnEvent},
		{"events come back when the platform is gone", eventsBackWithoutThePlatform},
		{"events come back when the script is killed", eventsBackAfterAKilledScript},
		{"a look whose query fails still says what the processes did", aLookWithoutItsQuery},
	} {
		t.Run(proof.name, func(t *testing.T) {
			t.Cleanup(func() {
				pod.sql(ctx, t, "DROP DATABASE IF EXISTS other; DROP DATABASE IF EXISTS app; SET GLOBAL event_scheduler = ON")
			})
			proof.prove(ctx, t, pod)
		})
	}
}

func scheduler(ctx context.Context, t *testing.T, pod containerPod) string {
	t.Helper()
	return pod.sql(ctx, t, "SELECT @@GLOBAL.event_scheduler")
}

func beats(ctx context.Context, t *testing.T, pod containerPod) int {
	t.Helper()
	n, err := strconv.Atoi(pod.sql(ctx, t, "SELECT COUNT(*) FROM other.beat"))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// quietWhileReplaying replays a change of about 12 s and requires that nothing wrote beside it.
func quietWhileReplaying(ctx context.Context, t *testing.T, pod containerPod, archive []byte) {
	t.Helper()
	replayed := make(chan error, 1)
	go func() { replayed <- replayWatched(ctx, t, pod, archive, time.Minute) }()
	time.Sleep(3 * time.Second)
	early, during := beats(ctx, t, pod), scheduler(ctx, t, pod)
	time.Sleep(5 * time.Second)
	late := beats(ctx, t, pod)
	if err := <-replayed; err != nil {
		t.Fatal(err)
	}
	if during != "OFF" || late != early {
		t.Errorf("scheduler %s during the replay; %d rows written by the event while it ran", during, late-early)
	}
}

func noEventWritesDuringAReplay(ctx context.Context, t *testing.T, pod containerPod) {
	archive := slowChange(ctx, t, pod, 6)
	pod.sql(ctx, t, tickingEvent)
	quietWhileReplaying(ctx, t, pod, archive)
	if got := scheduler(ctx, t, pod); got != "ON" {
		t.Fatalf("scheduler %s after the replay", got)
	}
	before := beats(ctx, t, pod)
	time.Sleep(2500 * time.Millisecond)
	if beats(ctx, t, pod) == before {
		t.Fatal("the event does not run again")
	}
}

func aRunningEventIsEnded(ctx context.Context, t *testing.T, pod containerPod) {
	archive := slowChange(ctx, t, pod, 6)
	pod.sql(ctx, t, "CREATE DATABASE other; CREATE TABLE other.beat (at TIMESTAMP(6))")
	statements := "DELIMITER //\nCREATE EVENT other.forever ON SCHEDULE AT CURRENT_TIMESTAMP DO " +
		"BEGIN WHILE TRUE DO INSERT INTO other.beat VALUES (NOW(6)); DO SLEEP(1); END WHILE; END//\n"
	cmd := []string{"mysql", "--defaults-extra-file=" + provisioner.MOCOAdminDefaultsFile}
	if err := pod.StreamExecInput(ctx, pod.id, cmd, strings.NewReader(statements), io.Discard); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	if beats(ctx, t, pod) == 0 {
		t.Fatal("the event never started")
	}
	quietWhileReplaying(ctx, t, pod, archive)
}

func eventsBackAfterAFailure(ctx context.Context, t *testing.T, pod containerPod) {
	pod.sql(ctx, t, tickingEvent)
	if err := replayWatched(ctx, t, pod, []byte("not an archive"), time.Minute); err == nil {
		t.Fatal("reported as replayed")
	}
	if got := scheduler(ctx, t, pod); got != "ON" {
		t.Fatalf("scheduler %s", got)
	}
}

func aSchedulerThatWasOffStaysOff(ctx context.Context, t *testing.T, pod containerPod) {
	archive := slowChange(ctx, t, pod, 1)
	pod.sql(ctx, t, "SET GLOBAL event_scheduler = OFF")
	if err := replayWatched(ctx, t, pod, archive, time.Minute); err != nil {
		t.Fatal(err)
	}
	after := scheduler(ctx, t, pod)
	_ = replayWatched(ctx, t, pod, []byte("not an archive"), time.Minute)
	if failed := scheduler(ctx, t, pod); after != "OFF" || failed != "OFF" {
		t.Fatalf("scheduler %s after a success, %s after a failure", after, failed)
	}
}

// hungScript starts the replay script on an input that never ends, as over a connection lost without a word,
// and returns once it runs.
func hungScript(ctx context.Context, t *testing.T, pod containerPod) (run string, stop func()) {
	t.Helper()
	run, err := newMySQLReplayRun()
	if err != nil {
		t.Fatal(err)
	}
	reader, writer := io.Pipe()
	execCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	tail := &mysqlTail{stopAt: time.Now(), files: []StoredObject{{Key: "k/binlog.000001.gz"}}}
	go func() {
		defer close(done)
		_ = pod.StreamExecInPod(execCtx, "", "", "", mysqlReplayCommand("bash", run, mysqlReplayScript(tail)), reader, io.Discard)
	}()
	time.Sleep(2 * time.Second)
	return run, func() {
		cancel()
		_ = writer.Close()
		<-done
	}
}

func followHung(ctx context.Context, pod containerPod, run string) error {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	adapter := &MySQLBackupAdapter{streamer: pod, replayLookEvery: 500 * time.Millisecond, replayStallLimit: 6 * time.Second}
	return adapter.followReplay(ctx, replayWatch{run: run}, &replayExec{done: make(chan struct{})})
}

func aHungReplayIsGivenUpBesideAnEvent(ctx context.Context, t *testing.T, pod containerPod) {
	pod.sql(ctx, t, tickingEvent)
	run, stop := hungScript(ctx, t, pod)
	defer stop()
	if err := followHung(ctx, pod, run); !errors.Is(err, ErrReplayStalled) {
		t.Fatalf("got %v", err)
	}
	if got := scheduler(ctx, t, pod); got != "ON" {
		t.Fatalf("scheduler %s after the replay was given up", got)
	}
}

// Our server ends in the middle: nobody follows, and the script alone must put the scheduler back.
func eventsBackWithoutThePlatform(ctx context.Context, t *testing.T, pod containerPod) {
	archive := slowChange(ctx, t, pod, 4)
	pod.sql(ctx, t, tickingEvent)
	run, err := newMySQLReplayRun()
	if err != nil {
		t.Fatal(err)
	}
	tail := &mysqlTail{stopAt: time.Now().Add(time.Hour), files: []StoredObject{{Key: "k/binlog.000001.gz"}}}
	sendAndHangUp(ctx, t, pod, mysqlReplayCommand("bash", run, mysqlReplayScript(tail)), archive, 3*time.Second)
	if got := scheduler(ctx, t, pod); got != "OFF" {
		t.Fatalf("scheduler %s while the script runs", got)
	}
	time.Sleep(10 * time.Second)
	if got, rows := scheduler(ctx, t, pod), pod.sql(ctx, t, "SELECT COUNT(*) FROM app.slow"); got != "ON" || rows != "4" {
		t.Fatalf("scheduler %s, %s rows", got, rows)
	}
}

// sendAndHangUp runs cmd with input on its stdin and closes the connection after a while, as a process that dies does.
func sendAndHangUp(ctx context.Context, t *testing.T, pod containerPod, cmd []string, input []byte, after time.Duration) {
	t.Helper()
	exec, err := pod.daemon.ContainerExecCreate(ctx, pod.id, container.ExecOptions{Cmd: cmd, AttachStdin: true, AttachStdout: true, AttachStderr: true})
	if err != nil {
		t.Fatal(err)
	}
	attached, err := pod.daemon.ContainerExecAttach(ctx, exec.ID, container.ExecStartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer attached.Close()
	if _, err := attached.Conn.Write(input); err != nil {
		t.Fatal(err)
	}
	if err := attached.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(after)
}

func eventsBackAfterAKilledScript(ctx context.Context, t *testing.T, pod containerPod) {
	pod.sql(ctx, t, tickingEvent)
	run, stop := hungScript(ctx, t, pod)
	defer stop()
	kill := `read -r _ pid < ` + mysqlReplayDir + `.pid; kill -9 "$pid"`
	if err := pod.StreamExec(ctx, pod.id, []string{"sh", "-c", kill}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := followHung(ctx, pod, run); err == nil {
		t.Fatal("reported as replayed")
	}
	if got := scheduler(ctx, t, pod); got != "ON" {
		t.Fatalf("scheduler %s", got)
	}
}

func aLookWithoutItsQuery(ctx context.Context, t *testing.T, pod containerPod) {
	run, stop := hungScript(ctx, t, pod)
	defer stop()
	move := func(from, to string) {
		if err := pod.StreamExec(ctx, pod.id, []string{"mv", from, to}, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	move(provisioner.MOCOAdminDefaultsFile, "/tmp/held.cnf")
	defer move("/tmp/held.cnf", provisioner.MOCOAdminDefaultsFile)
	adapter := &MySQLBackupAdapter{streamer: pod}
	state, progress, err := adapter.lookAtReplay(ctx, replayWatch{run: run})
	if err != nil || state != replaySaidRunning || !strings.Contains(progress, "rchar") {
		t.Fatalf("state %q, progress %q, err %v", state, progress, err)
	}
}
