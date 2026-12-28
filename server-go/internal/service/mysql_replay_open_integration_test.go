//go:build integration

package service

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"

	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-1260: a server MOCO has loaded takes writes with events off, and each unwanted path of the replay ends.
//
// Run: go test -tags=integration ./internal/service/ -run TestMySQLReplayPathsOnARealServer -v

func TestMySQLReplayPathsOnARealServer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Minute)
	defer cancel()
	pod := startWatchedServer(ctx, t)
	disabled := startWatchedServer(ctx, t, "--event-scheduler=DISABLED")
	for _, proof := range []struct {
		name  string
		prove func(context.Context, *testing.T, containerPod)
	}{
		{"an event cannot fire between opening writes and the replay", noEventBetweenOpeningAndReplay},
		{"an event running when writes open is ended", aRunningEventIsEndedOnOpening},
		{"the scheduler is put back after success and failure", theSchedulerComesBack},
		{"a full disk under the events note", aFullDiskUnderTheEventsNote},
		{"a script that never started", aScriptThatNeverStarted},
		{"a user without the right to switch events", aUserWithoutTheRight},
		{"an empty and a large log", emptyAndLargeLogs},
		{"the script twice at once", theScriptTwiceAtOnce},
		{"the server is restarted half way", theServerRestartedHalfWay},
	} {
		t.Run(proof.name, func(t *testing.T) {
			t.Cleanup(func() {
				pod.sql(ctx, t, "SET GLOBAL read_only = OFF; DROP DATABASE IF EXISTS other; DROP DATABASE IF EXISTS app; SET GLOBAL event_scheduler = ON")
			})
			proof.prove(ctx, t, pod)
		})
	}
	t.Run("a disabled scheduler stays disabled", func(t *testing.T) { aDisabledSchedulerStays(ctx, t, disabled) })
}

// openAsThePlatform opens a server that is read-only, as MOCO's load leaves it, the way a restore does.
func openAsThePlatform(ctx context.Context, pod containerPod) (string, error) {
	adapter := &MySQLBackupAdapter{streamer: pod}
	return openForReplay(ctx, func(ctx context.Context, statements string) (string, error) {
		return adapter.mysqlBatch(ctx, "", "", statements)
	})
}

func readOnly(ctx context.Context, t *testing.T, pod containerPod) string {
	t.Helper()
	return pod.sql(ctx, t, "SELECT @@GLOBAL.super_read_only")
}

const windowBase = "CREATE DATABASE app; CREATE TABLE app.log (id INT AUTO_INCREMENT PRIMARY KEY, note VARCHAR(20)); " +
	"CREATE TABLE app.nokey (note VARCHAR(20)); INSERT INTO app.log (note) VALUES ('base'),('old')"

// changedAfterTheBase is the binlog of change made to windowBase, on a server left holding only windowBase.
func changedAfterTheBase(ctx context.Context, t *testing.T, pod containerPod, change string) []byte {
	t.Helper()
	archive := recorded(ctx, t, pod, append(strings.Split(windowBase, "; ")[1:],
		"RESET BINARY LOGS AND GTIDS", "SET @@GLOBAL.gtid_purged = CONCAT(@@server_uuid, ':1-1000000')", change))
	pod.sql(ctx, t, windowBase)
	return archive
}

func noEventBetweenOpeningAndReplay(ctx context.Context, t *testing.T, pod containerPod) {
	for _, window := range []struct{ name, change, event, log, nokey string }{
		{"insert with a generated key", "INSERT INTO app.log (note) VALUES ('customer')", "INSERT INTO app.log (note) VALUES ('event')", "base,old,customer", ""},
		{"insert without a key", "INSERT INTO app.nokey VALUES ('customer')", "INSERT INTO app.nokey VALUES ('event')", "base,old", "customer"},
		{"purge of old rows", "UPDATE app.log SET note='renewed' WHERE note='old'", "DELETE FROM app.log WHERE note='old'", "base,renewed", ""},
	} {
		t.Run(window.name, func(t *testing.T) {
			archive := changedAfterTheBase(ctx, t, pod, window.change)
			// Made while the scheduler is off, so that it has not fired when the load ends.
			pod.sql(ctx, t, "SET GLOBAL event_scheduler = OFF; CREATE EVENT app.tick ON SCHEDULE EVERY 1 SECOND DO "+window.event+
				"; SET GLOBAL super_read_only = ON; SET GLOBAL event_scheduler = ON")
			events, err := openAsThePlatform(ctx, pod)
			if err != nil {
				t.Fatal(err)
			}
			time.Sleep(2500 * time.Millisecond)
			const held = "SELECT CONCAT((SELECT GROUP_CONCAT(note ORDER BY id) FROM app.log), ';', (SELECT COUNT(*) FROM app.nokey))"
			before := pod.sql(ctx, t, held)
			err = replayOpened(ctx, t, pod, archive, time.Minute, events)
			if err != nil {
				t.Fatalf("replay: %v (before it: %s)", err, before)
			}
			if after := scheduler(ctx, t, pod); after != "ON" {
				t.Errorf("scheduler %s", after)
			}
			// The event runs again once the replay has ended, so what the replay left is read without its rows.
			pod.sql(ctx, t, "DROP EVENT app.tick")
			got := pod.sql(ctx, t, "SELECT GROUP_CONCAT(note ORDER BY id) FROM app.log WHERE note <> 'event'")
			nokey := pod.sql(ctx, t, "SELECT IFNULL(GROUP_CONCAT(note), '') FROM app.nokey WHERE note <> 'event'")
			if before != "base,old;0" || got != window.log || nokey != window.nokey {
				t.Errorf("before the replay %q; after it log %q, without a key %q", before, got, nokey)
			}
		})
	}
}

func aRunningEventIsEndedOnOpening(ctx context.Context, t *testing.T, pod containerPod) {
	pod.sql(ctx, t, "CREATE DATABASE other; CREATE TABLE other.beat (at TIMESTAMP(6))")
	statements := "DELIMITER //\nCREATE EVENT other.late ON SCHEDULE AT CURRENT_TIMESTAMP DO " +
		"BEGIN DO SLEEP(6); INSERT INTO other.beat VALUES (NOW(6)); END//\n"
	cmd := []string{"mysql", "--defaults-extra-file=" + provisioner.MOCOAdminDefaultsFile}
	if err := pod.StreamExecInput(ctx, pod.id, cmd, strings.NewReader(statements), io.Discard); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1500 * time.Millisecond)
	pod.sql(ctx, t, "SET GLOBAL super_read_only = ON")
	if _, err := openAsThePlatform(ctx, pod); err != nil {
		t.Fatal(err)
	}
	time.Sleep(7 * time.Second)
	if rows := beats(ctx, t, pod); rows != 0 {
		t.Fatalf("the running event wrote %d rows after writes opened", rows)
	}
}

func theSchedulerComesBack(ctx context.Context, t *testing.T, pod containerPod) {
	for _, was := range []string{"ON", "OFF"} {
		t.Run(was, func(t *testing.T) {
			archive := slowChange(ctx, t, pod, 1)
			pod.sql(ctx, t, "SET GLOBAL event_scheduler = "+was)
			succeeded := openedAndReplayed(ctx, t, pod, archive, was)
			if succeeded != nil {
				t.Fatal(succeeded)
			}
			afterSuccess := scheduler(ctx, t, pod)
			if openedAndReplayed(ctx, t, pod, []byte("not an archive"), was) == nil {
				t.Fatal("reported as replayed")
			}
			if after := scheduler(ctx, t, pod); afterSuccess != was || after != was {
				t.Fatalf("scheduler %s after a success, %s after a failure", afterSuccess, after)
			}
		})
	}
}

// openedAndReplayed opens a read-only server as a restore does, which must find its scheduler as was, and replays.
func openedAndReplayed(ctx context.Context, t *testing.T, pod containerPod, archive []byte, was string) error {
	t.Helper()
	pod.sql(ctx, t, "SET GLOBAL super_read_only = ON")
	events, err := openAsThePlatform(ctx, pod)
	if err != nil || events != was {
		t.Fatalf("found %q, %v", events, err)
	}
	return replayOpened(ctx, t, pod, archive, time.Minute, events)
}

func aDisabledSchedulerStays(ctx context.Context, t *testing.T, pod containerPod) {
	archive := slowChange(ctx, t, pod, 1)
	pod.sql(ctx, t, "SET GLOBAL super_read_only = ON")
	events, err := openAsThePlatform(ctx, pod)
	if err != nil || events != "DISABLED" {
		t.Fatalf("found %q, %v", events, err)
	}
	if err := replayOpened(ctx, t, pod, archive, time.Minute, events); err != nil {
		t.Fatal(err)
	}
	if err := replayOpened(ctx, t, pod, []byte("not an archive"), time.Minute, events); err == nil {
		t.Fatal("reported as replayed")
	}
	if got := scheduler(ctx, t, pod); got != "DISABLED" {
		t.Fatalf("scheduler %s", got)
	}
}

func aFullDiskUnderTheEventsNote(ctx context.Context, t *testing.T, pod containerPod) {
	archive := slowChange(ctx, t, pod, 1)
	note := mysqlReplayDir + ".events"
	if err := pod.StreamExec(ctx, pod.id, []string{"ln", "-sfn", "/dev/full", note}, io.Discard); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pod.StreamExec(ctx, pod.id, []string{"rm", "-f", note}, io.Discard) }()
	pod.sql(ctx, t, "SET GLOBAL super_read_only = ON")
	events, err := openAsThePlatform(ctx, pod)
	if err != nil {
		t.Fatal(err)
	}
	if err := replayOpened(ctx, t, pod, archive, time.Minute, events); err == nil {
		t.Fatal("reported as replayed")
	}
	if got := scheduler(ctx, t, pod); got != "ON" {
		t.Fatalf("scheduler %s", got)
	}
}

// The exec failed before the script ran, on a server already opened: the stop alone puts events back.
func aScriptThatNeverStarted(ctx context.Context, t *testing.T, pod containerPod) {
	pod.sql(ctx, t, "SET GLOBAL event_scheduler = OFF")
	adapter := &MySQLBackupAdapter{streamer: pod, replayLookEvery: 500 * time.Millisecond, replayStallLimit: time.Minute}
	stream := &replayExec{done: make(chan struct{}), err: errors.New("unable to upgrade connection")}
	close(stream.done)
	if err := adapter.followReplay(ctx, replayWatch{run: "replay-never", events: "ON"}, stream); err == nil {
		t.Fatal("reported as replayed")
	}
	if got := scheduler(ctx, t, pod); got != "ON" {
		t.Fatalf("scheduler %s", got)
	}
}

func aUserWithoutTheRight(ctx context.Context, t *testing.T, pod containerPod) {
	archive := slowChange(ctx, t, pod, 1)
	pod.sql(ctx, t, "CREATE USER IF NOT EXISTS weak@localhost; GRANT SELECT ON *.* TO weak@localhost")
	swap := func(script string) {
		if err := pod.StreamExec(ctx, pod.id, []string{"sh", "-c", script}, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	file := provisioner.MOCOAdminDefaultsFile
	swap(`cp ` + file + ` /tmp/strong.cnf; sed 's/user=root/user=weak/' /tmp/strong.cnf > ` + file)
	restore := func() { swap(`cp /tmp/strong.cnf ` + file) }
	defer restore()
	replayed := replayWatched(ctx, t, pod, archive, time.Minute)
	restore()
	pod.sql(ctx, t, "SET GLOBAL super_read_only = ON")
	swap(`sed 's/user=root/user=weak/' /tmp/strong.cnf > ` + file)
	_, opened := openAsThePlatform(ctx, pod)
	restore()
	if replayed == nil || opened == nil {
		t.Fatalf("replay %v, opening %v", replayed, opened)
	}
	if got, ro := scheduler(ctx, t, pod), readOnly(ctx, t, pod); got != "ON" || ro != "1" {
		t.Fatalf("scheduler %s, read-only %s", got, ro)
	}
}

func emptyAndLargeLogs(ctx context.Context, t *testing.T, pod containerPod) {
	t.Run("a log with no bytes is a failure", func(t *testing.T) {
		if err := replayOpened(ctx, t, pod, tailArchive(t, nil), time.Minute, "ON"); err == nil {
			t.Fatal("reported as replayed")
		}
	})
	t.Run("a log with no changes is replayed", func(t *testing.T) {
		archive := recorded(ctx, t, pod, []string{"DO 1"})
		if err := replayOpened(ctx, t, pod, archive, time.Minute, "ON"); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a log of 128 MiB of rows", func(t *testing.T) {
		archive := recordedChange(ctx, t, pod, 17)
		if err := replayOpened(ctx, t, pod, archive, time.Minute, "ON"); err != nil {
			t.Fatal(err)
		}
		if rows := pod.sql(ctx, t, "SELECT COUNT(*) FROM app.big"); rows != "131072" {
			t.Fatalf("%s rows", rows)
		}
	})
}

// The project's restore lease keeps the platform from doing this; it must still not end as two successes, leave
// events off or apply a change twice.
func theScriptTwiceAtOnce(ctx context.Context, t *testing.T, pod containerPod) {
	archive := slowChange(ctx, t, pod, 4)
	pod.sql(ctx, t, tickingEvent)
	ended := make(chan error, 2)
	for range 2 {
		go func() { ended <- replayOpened(ctx, t, pod, archive, time.Minute, "ON") }()
		time.Sleep(1500 * time.Millisecond)
	}
	first, second := <-ended, <-ended
	time.Sleep(12 * time.Second)
	if first == nil && second == nil {
		t.Error("both reported as replayed")
	}
	if got, rows := scheduler(ctx, t, pod), pod.sql(ctx, t, "SELECT COUNT(*) FROM app.slow"); got != "ON" || rows > "4" || len(rows) != 1 {
		t.Errorf("scheduler %s, %s rows", got, rows)
	}
}

func theServerRestartedHalfWay(ctx context.Context, t *testing.T, pod containerPod) {
	archive := slowChange(ctx, t, pod, 10)
	replayed := make(chan error, 1)
	go func() { replayed <- replayOpened(ctx, t, pod, archive, time.Minute, "ON") }()
	time.Sleep(6 * time.Second)
	now := 0
	if err := pod.daemon.ContainerRestart(ctx, pod.id, container.StopOptions{Timeout: &now}); err != nil {
		t.Fatal(err)
	}
	err := <-replayed
	if err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a replay cut by a restart ended with %v", err)
	}
	waitForServer(ctx, t, pod)
	rows := pod.sql(ctx, t, "SELECT COUNT(*) FROM app.slow")
	time.Sleep(5 * time.Second)
	if later, got := pod.sql(ctx, t, "SELECT COUNT(*) FROM app.slow"), scheduler(ctx, t, pod); later != rows || rows == "10" || got != "ON" {
		t.Fatalf("%s rows, then %s; scheduler %s", rows, later, got)
	}
}

func waitForServer(ctx context.Context, t *testing.T, pod containerPod) {
	t.Helper()
	ping := []string{"mysql", "--defaults-extra-file=" + provisioner.MOCOAdminDefaultsFile, "-e", "SELECT 1"}
	for deadline := time.Now().Add(2 * time.Minute); pod.StreamExec(ctx, pod.id, ping, io.Discard) != nil; time.Sleep(time.Second) {
		if time.Now().After(deadline) {
			t.Fatal("the server did not come back")
		}
	}
}
