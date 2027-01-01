//go:build integration

package provisioner

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerexec"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// archivedServer starts a server that saves its log, backs it up, and then waits for a standby nobody runs.
const archivedServer = `set -e
mkdir -p /tmp/wal
initdb -A trust -U postgres -D /tmp/live >/dev/null
printf "archive_mode = on\narchive_command = 'cp %%p /tmp/wal/%%f'\nlisten_addresses = ''\nunix_socket_directories = '/tmp'\n" >> /tmp/live/postgresql.conf
pg_ctl -D /tmp/live -w -l /tmp/live.log start >/dev/null
pg_basebackup -D /tmp/base -c fast -X none 2>/dev/null
psql -qX -c "CREATE TABLE kept (what text)" -c "INSERT INTO kept VALUES ('before')" -c "ALTER SYSTEM SET synchronous_standby_names = 'nobody'" -c "SELECT pg_reload_conf()" >/dev/null`

// restoredTo prints what a restore to the time $1 in the folder $2 holds, or the end of the recovery's log.
const restoredTo = `cp -a /tmp/base "$2"; mkdir "$2.socket"
printf "archive_mode = off\nunix_socket_directories = '%s'\nrestore_command = 'cp /tmp/wal/%%f %%p'\nrecovery_target_time = '%s'\nrecovery_target_action = promote\n" "$2.socket" "$1" >> "$2/postgresql.conf"
touch "$2/recovery.signal"
pg_ctl -D "$2" -w -l "$2.log" start >/dev/null 2>&1
for i in $(seq 60); do
  pg_ctl -D "$2" status >/dev/null || { grep FATAL "$2.log" | head -1; exit 0; }
  [ "$(PGHOST=$2.socket psql -tAqX -c 'SELECT pg_is_in_recovery()' 2>/dev/null)" = f ] && break
  sleep 1
done
PGHOST=$2.socket psql -tAqX -c "SELECT string_agg(what, ',') FROM kept" 2>&1
pg_ctl -D "$2" -w -m fast stop >/dev/null`

// EXC-1561 on every Postgres we run: nobody writes after the pause asked, and a recovery from what the
// stopped database left still reaches the moment that was noted, with what was written before it. A minute later it does not.
func TestTheNotedMomentIsReachedByARecovery(t *testing.T) {
	for name, image := range map[string]string{"16": testimages.Postgres16, "17": testimages.Postgres17, "18": testimages.Postgres18} {
		t.Run(name, func(t *testing.T) {
			run := postgresShell(t, image)
			run("bash", "-c", archivedServer)
			moment, _, _ := strings.Cut(strings.TrimSpace(run(lastRestorableCommand...)), "\n")
			at, err := time.Parse(time.RFC3339Nano, moment)
			if err != nil || time.Since(at).Abs() > 5*time.Minute {
				t.Fatalf("noted %q: %v", moment, err)
			}
			run("pg_ctl", "-D", "/tmp/live", "-w", "-m", "fast", "stop")
			if got := strings.TrimSpace(run("bash", "-c", restoredTo, "restore", recoveryTime(at), "/tmp/noted")); got != "before" {
				t.Errorf("a restore to the noted moment holds %q", got)
			}
			later := recoveryTime(at.Add(time.Minute))
			if got := run("bash", "-c", restoredTo, "restore", later, "/tmp/later"); !strings.Contains(got, "recovery ended before configured recovery target was reached") {
				t.Errorf("a restore to a minute later: %q", got)
			}
		})
	}
}

// recoveryTime writes a moment as it reaches Postgres: the platform hands it to CloudNativePG, which turns the Z into
// +00:00, because Postgres takes no Z in its configuration.
func recoveryTime(at time.Time) string {
	return strings.TrimSuffix(domain.ZonedTime{Time: at}.RecoveryTime(), "Z") + "+00:00"
}

// postgresShell runs commands as postgres beside the image's own binaries; the image's server is not started.
func postgresShell(t *testing.T, image string) func(command ...string) string {
	t.Helper()
	ctx := context.Background()
	if err := imagepull.EnsureLocal(ctx, image); err != nil {
		t.Fatal(err)
	}
	box, err := containerstart.Start(ctx, func() (testcontainers.Container, error) {
		return testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
			ContainerRequest: testcontainers.ContainerRequest{Image: image, Entrypoint: []string{"sleep", "1200"}}, Started: true,
		})
	}, containerstart.Terminate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = box.Terminate(context.Background()) })
	return func(command ...string) string {
		return containerexec.Must(ctx, t, box, command, tcexec.WithUser("postgres"), tcexec.WithEnv([]string{"PGHOST=/tmp", "PGUSER=postgres"}))
	}
}
