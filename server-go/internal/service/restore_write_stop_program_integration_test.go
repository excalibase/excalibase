//go:build integration

package service

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// busyPostgres starts a real Postgres held to two cores that other work keeps busy, and answers a
// function that runs a superuser script in it.
func busyPostgres(ctx context.Context, t *testing.T) func(args []string, script string) (string, error) {
	t.Helper()
	if err := imagepull.EnsureLocal(ctx, testimages.Postgres17); err != nil {
		t.Fatalf("pull the database image: %v", err)
	}
	name := fmt.Sprintf("it-hba-program-%d", time.Now().UnixNano()%1_000_000)
	run := exec.CommandContext(ctx, "docker", "run", "-d", "--name", name, "--cpus", "2", "--tmpfs", "/var/lib/postgresql/data",
		"-e", "POSTGRES_HOST_AUTH_METHOD=trust", imagepull.Mirrored(testimages.Postgres17))
	if out, err := run.CombinedOutput(); err != nil {
		t.Fatalf("start postgres: %v: %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "-v", name).Run() })
	for exec.CommandContext(ctx, "docker", "exec", name, "pg_isready", "-h", "127.0.0.1").Run() != nil {
		select {
		case <-ctx.Done():
			t.Fatal("postgres did not come up")
		case <-time.After(time.Second):
		}
	}
	for range 6 {
		if err := exec.CommandContext(ctx, "docker", "exec", "-d", name, "sh", "-c", "while :; do :; done").Run(); err != nil {
			t.Fatalf("load: %v", err)
		}
	}
	return func(args []string, script string) (string, error) {
		cmd := exec.CommandContext(ctx, "docker", append([]string{"exec", "-i", name}, args...)...)
		cmd.Stdin = strings.NewReader(script)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
}

func TestTheHBAEditNeverLosesItsProgramsPipe_Postgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	psql := busyPostgres(ctx, t)
	carryingOn := []string{"psql", "-U", "postgres", "-tAqX", "-v", "ON_ERROR_STOP=0", "-f", "-"}

	const calls = 300
	edit := fmt.Sprintf(hbaEditFormat, dropRejectEdit)
	out, err := psql(carryingOn, strings.Repeat(edit, calls))
	if failed := strings.Count(out, "ERROR:"); err != nil || failed > 0 {
		t.Errorf("%d of %d edits failed (%v): %.300s", failed, calls, err, out)
	}
	for script, rejects := range map[string]int{closeHBASQL: 1, reopenHBASQL: 0} {
		if out, err := psql(superuserScriptCommand, script); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		got, err := psql(superuserScriptCommand, "SELECT count(*) FROM pg_read_file(current_setting('hba_file')) AS f, "+
			"regexp_matches(f, 'excalibase-restore', 'g');\n")
		if err != nil || strings.TrimSpace(got) != fmt.Sprint(rejects) {
			t.Errorf("reject lines = %q (%v), want %d", got, err, rejects)
		}
	}
	// A sed that fails still fails the statement.
	out, err = psql(superuserScriptCommand, fmt.Sprintf(hbaEditFormat, "not-a-sed-command"))
	if err == nil {
		t.Errorf("a failing sed was taken for success: %s", out)
	}
}
