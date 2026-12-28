package service

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// The exec a replay runs over can stay open after its script has ended, and can end cleanly when its
// connection was lost. So its end decides nothing: the script writes its own outcome in the pod, and the
// platform asks for it with short execs that each have a deadline (EXC-1260).

// ErrReplayStalled fails a restore whose replay showed no movement for mysqlReplayStallLimit. Its text is
// written for whoever restores.
var ErrReplayStalled = errors.New("the restore did not complete: replaying the changes made after the backup stopped moving " +
	"and was given up; restore again and choose the time of a backup, which needs no replay")

const (
	mysqlReplayLookEvery = 15 * time.Second
	// mysqlReplayStallLimit is how long nothing a replay reads or writes may change. There is no limit on how long
	// a replay that moves may take.
	mysqlReplayStallLimit = 30 * time.Minute
	// mysqlReplayExecLimit bounds each short exec beside a replay: a look, a stop, a purge.
	mysqlReplayExecLimit = 2 * time.Minute

	mysqlReplayLookName = "replay-look"
	mysqlReplayKillName = "replay-stop"

	// What a look answers, as "state=<one of these>".
	replaySaidOK      = "ok"
	replaySaidFailed  = "failed"
	replaySaidRunning = "running"
	replaySaidGone    = "gone"
	replaySaidAbsent  = "absent"
)

// RestoreReplayStalledFormat is RestorePutBackFormat where the replay after the backup stopped moving.
const RestoreReplayStalledFormat = RestorePutBackFormat + ". Replaying the changes made after the backup stopped moving " +
	"and was given up; the time of a backup needs no replay"

// putBackAnswer is what a rollback after cause says.
func putBackAnswer(cause error) string {
	var lost *onceEventLost
	switch {
	case errors.As(cause, &lost):
		// The time and the backup of the put-back stay to be filled in.
		return fmt.Sprintf(RestoreOnceEventFormat, "%s", "%s", lost.event, lost.backupAt)
	case errors.Is(cause, ErrRestoreTargetNotReached):
		return RestorePointNotFoundFormat
	case errors.Is(cause, ErrReplayStalled):
		return RestoreReplayStalledFormat
	}
	return RestorePutBackFormat
}

// mysqlReplayCommand is script as the run named run. The name is in the script's own text, so that the process
// that carries it can be told from another: a shell is only ever given "-c" and a script.
func mysqlReplayCommand(shell, run, script string) []string {
	return []string{shell, "-c", "run=" + run + "\n" + script}
}

// mysqlReplayEventsShell turns the event scheduler off and back on as it was, noted in a file so that whoever
// stops a script that could not do it does. An event already running is ended: it would go on writing.
const mysqlReplayEventsShell = `events_off() {
  [ -n "$events" ] || events=$("${client[@]}" --batch --skip-column-names -e "SELECT @@GLOBAL.event_scheduler")
  echo "$run $events" > "$dir.events"
  [ "$events" = ON ] || return 0
  "${client[@]}" -e "SET GLOBAL event_scheduler = OFF"
  running=$("${client[@]}" --batch --skip-column-names -e "SELECT CONCAT('KILL ', PROCESSLIST_ID, ';') FROM performance_schema.threads WHERE NAME = 'thread/sql/event_worker'")
  [ -z "$running" ] || "${client[@]}" --force -e "$running" || :
}
events_back() { [ "$events" != ON ] || "${client[@]}" -e "SET GLOBAL event_scheduler = ON"; }`

// mysqlReplayWord reads what the run named $run left in a file; another run's word is not ours.
const mysqlReplayWord = `dir=` + mysqlReplayDir + `
word() { [ -f "$1" ] && read -r t w < "$1" && [ "$t" = "$run" ] && echo "$w"; }
pid=$(word "$dir.pid")
alive=
if [ -n "$pid" ] && grep -qaF -- "$run" "/proc/$pid/cmdline" 2>/dev/null; then alive=1; fi
`

// mysqlReplayFamily lists the script's process and its children.
const mysqlReplayFamily = `family() {
for p in /proc/[0-9]*; do
  read -r line 2>/dev/null < "$p/stat" || continue
  set -- ${line##*\) }
  if [ "$2" = "$pid" ] || [ "${p#/proc/}" = "$pid" ]; then echo "${p#/proc/}"; fi
done
}
`

// mysqlReplayServerPart starts, on a line of its own, what a look got from the server. A query that fails or
// takes too long leaves it out, and what the processes did still counts.
const mysqlReplayServerPart = "server\n"

// mysqlReplayLookScript says what became of the run and, while it runs, everything that shows it moving:
// what its processes have read and written, the size of the unpacked files, what the server's process has read
// and written (a large commit shows nowhere else), the rows and data it has handled and what it has executed.
// The server's own figures are in steps (64 MiB for its process, 16 MiB for InnoDB's data), so that what the
// looks and the purges beside a replay make it do does not count.
// Aliveness is read before the outcome, which is written before the script exits.
const mysqlReplayLookScript = "# " + mysqlReplayLookName + "\n" + mysqlReplayWord + `said=$(word "$dir.end")
if [ -n "$said" ]; then echo "state=$said"; exit 0; fi
[ -n "$pid" ] || { echo state=absent; exit 0; }
[ -n "$alive" ] || { echo state=gone; exit 0; }
echo state=running
` + mysqlReplayFamily + `for p in $(family); do echo "$p"; grep -E '^(rchar|wchar):' "/proc/$p/io" 2>/dev/null; done
du -sk "$dir" 2>/dev/null
for p in /proc/[0-9]*; do
  [ "$(cat "$p/comm" 2>/dev/null)" = mysqld ] || continue
  while read -r name bytes; do
    case $name in rchar:|wchar:) echo "mysqld $name $((bytes / 67108864))";; esac
  done 2>/dev/null < "$p/io"
done
if answer=$(timeout 30 mysql --defaults-extra-file=` + provisioner.MOCOAdminDefaultsFile + ` --batch --skip-column-names -e "SELECT VARIABLE_NAME, IF(VARIABLE_NAME LIKE 'Innodb_data%', VARIABLE_VALUE DIV 16777216, VARIABLE_VALUE) FROM performance_schema.global_status WHERE VARIABLE_NAME IN ('Innodb_rows_inserted','Innodb_rows_updated','Innodb_rows_deleted','Innodb_rows_read','Innodb_data_read','Innodb_data_written') ORDER BY VARIABLE_NAME; SELECT @@GLOBAL.gtid_executed"); then
  printf '` + mysqlReplayServerPart + `%s\n' "$answer"
fi
`

// mysqlReplayKillScript ends a run that failed, so that it writes no further, and turns events back on where
// the script turned them off and could not undo it.
const mysqlReplayKillScript = "# " + mysqlReplayKillName + "\n" + mysqlReplayWord + mysqlReplayFamily + `if [ -n "$alive" ]; then
  kill -9 $(family) 2>/dev/null
  rm -rf "$dir"
fi
[ "${events:-$(word "$dir.events")}" != ON ] || timeout 30 mysql --defaults-extra-file=` + provisioner.MOCOAdminDefaultsFile + ` -e "SET GLOBAL event_scheduler = ON"
`

func newMySQLReplayRun() (string, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("name a replay run: %w", err)
	}
	return "replay-" + hex.EncodeToString(raw), nil
}

// replayExec is the exec a replay's script runs over. err is read only once done is closed.
type replayExec struct {
	done chan struct{}
	err  error
}

// replayWatch is one replay that is being waited for.
type replayWatch struct {
	namespace, pod, run string
	// events is the scheduler as the platform found it, so that a script that never noted it is still undone.
	events string
}

func orDefault(value, fallback time.Duration) time.Duration {
	if value == 0 {
		return fallback
	}
	return value
}

// followReplay waits for the script's own word. It returns nil only when the script said it succeeded. The
// stream may end first, in any way: a script that is still running is waited for and never started again.
// After a failure the script is stopped and what it changed on the server is put back. Where the caller itself
// ends, the script goes on and puts it back on its own.
func (a *MySQLBackupAdapter) followReplay(ctx context.Context, watch replayWatch, stream *replayExec) error {
	err := a.awaitReplay(ctx, watch, stream)
	if err != nil && ctx.Err() == nil {
		a.stopReplay(ctx, watch)
	}
	return err
}

func (a *MySQLBackupAdapter) awaitReplay(ctx context.Context, watch replayWatch, stream *replayExec) error {
	ticker := time.NewTicker(orDefault(a.replayLookEvery, mysqlReplayLookEvery))
	defer ticker.Stop()
	limit := orDefault(a.replayStallLimit, mysqlReplayStallLimit)
	streamEnded, progressed, ran := stream.done, replayProgress{moved: time.Now()}, false
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-streamEnded:
			streamEnded = nil // look at once
		case <-ticker.C:
		}
		state, progress, err := a.lookAtReplay(ctx, watch)
		switch {
		case err != nil:
			log.Printf("replay in %s: ask how it goes: %v", watch.namespace, err)
		case state == replaySaidOK:
			return nil
		case state == replaySaidFailed:
			return a.replayFailure(stream, "the replay script failed")
		case state == replaySaidGone:
			return a.replayFailure(stream, "the replay script ended without saying how")
		case state == replaySaidAbsent && (ran || streamEnded == nil):
			return a.replayFailure(stream, "the pod has no trace of the replay")
		case state == replaySaidRunning:
			ran = true
			progressed.take(progress)
		}
		if time.Since(progressed.moved) > limit {
			return fmt.Errorf("%w (nothing moved for %s)", ErrReplayStalled, limit)
		}
	}
}

// replayProgress is what the looks have seen of a replay, and when it last changed. The processes' figures and
// the server's are kept apart: a look without the server's is not a change.
type replayProgress struct {
	processes, server string
	moved             time.Time
}

func (p *replayProgress) take(look string) {
	processes, server, answered := strings.Cut(look, mysqlReplayServerPart)
	if processes != p.processes || answered && server != p.server {
		p.moved = time.Now()
	}
	p.processes = processes
	if answered {
		p.server = server
	}
}

// replayFailure adds what the stream said, which carries the script's own words when it ends as it should.
func (a *MySQLBackupAdapter) replayFailure(stream *replayExec, what string) error {
	select {
	case <-stream.done:
		if stream.err != nil {
			return fmt.Errorf(whatFailedFormat, what, stream.err)
		}
	case <-time.After(orDefault(a.replayLookEvery, mysqlReplayLookEvery)):
	}
	return errors.New(what)
}

func (a *MySQLBackupAdapter) lookAtReplay(ctx context.Context, watch replayWatch) (state, progress string, err error) {
	said, err := a.besideReplay(ctx, watch, mysqlReplayLookScript)
	if err != nil {
		return "", "", err
	}
	first, progress, _ := strings.Cut(said, "\n")
	state, known := strings.CutPrefix(first, "state=")
	if !known {
		return "", "", fmt.Errorf("unreadable answer %q", first)
	}
	return state, progress, nil
}

func (a *MySQLBackupAdapter) stopReplay(ctx context.Context, watch replayWatch) {
	script := "events='" + watch.events + "'\n" + mysqlReplayKillScript
	if _, err := a.besideReplay(context.WithoutCancel(ctx), watch, script); err != nil {
		log.Printf("WARNING: replay in %s: stop the script that was given up: %v", watch.namespace, err)
	}
}

// besideReplay runs a short script in the replaying pod, under its own deadline.
func (a *MySQLBackupAdapter) besideReplay(ctx context.Context, watch replayWatch, script string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, orDefault(a.replayExecLimit, mysqlReplayExecLimit))
	defer cancel()
	var out bytes.Buffer
	cmd := mysqlReplayCommand("sh", watch.run, script)
	if err := a.streamer.StreamExecInPod(ctx, watch.namespace, watch.pod, provisioner.MOCOMySQLContainer, cmd, nil, &out); err != nil {
		return "", err
	}
	return out.String(), nil
}
