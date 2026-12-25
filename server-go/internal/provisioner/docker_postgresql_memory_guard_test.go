package provisioner

import (
	"context"
	"errors"
	"github.com/excalibase/provisioning-poc/internal/dbscript"
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/testutil/proxyexec"
)

const (
	guardAutoConf  = "/var/lib/postgresql/data/postgresql.auto.conf"
	guardReadSmall = "max_parallel_workers_per_gather=2=\njit=on=\nhash_mem_multiplier=2=\nwork_mem=4MB=\n"
)

// guardExec answers each script in turn and keeps what it was sent.
type guardExec struct {
	*mockDockerClient
	answers []string
	errs    []error
	cmds    [][]string
	sent    []string
}

func (g *guardExec) ExecInContainerStdin(_ context.Context, _ string, cmd []string, stdin string) (string, error) {
	proxyexec.Check(cmd)
	call := len(g.sent)
	g.cmds = append(g.cmds, cmd)
	g.sent = append(g.sent, stdin)
	var out string
	var err error
	if call < len(g.answers) {
		out = g.answers[call]
	}
	if call < len(g.errs) {
		err = g.errs[call]
	}
	if err == nil && strings.Contains(stdin, dbscript.Done) {
		out += "\n" + dbscript.Done + "\n"
	}
	return out, err
}

func alterStatements(script string) []string {
	var found []string
	for _, line := range strings.Split(script, "\n") {
		if strings.HasPrefix(line, "ALTER SYSTEM ") {
			found = append(found, line)
		}
	}
	slices.Sort(found)
	return found
}

func TestSetMemoryGuard_SendsOnlyWhatDiffersAndReloads(t *testing.T) {
	small, large := config.TierConfig{Memory: "512Mi"}, config.TierConfig{Memory: "4Gi"}
	for name, tc := range map[string]struct {
		tier    config.TierConfig
		current string
		want    []string
	}{
		"a small plan gets all four": {small, guardReadSmall, []string{
			"ALTER SYSTEM SET hash_mem_multiplier = '1';", "ALTER SYSTEM SET jit = 'off';", "ALTER SYSTEM SET max_parallel_workers_per_gather = '0';", "ALTER SYSTEM SET work_mem = '1MB';"}},
		"a small plan gets the one that is missing": {small,
			"max_parallel_workers_per_gather=0=" + guardAutoConf + "\njit=off=" + guardAutoConf + "\nwork_mem=1MB=" + guardAutoConf + "\n",
			[]string{"ALTER SYSTEM SET hash_mem_multiplier = '1';"}},
		"a guarded small plan is left alone": {small, "max_parallel_workers_per_gather=0=\njit=off=\nhash_mem_multiplier=1=\nwork_mem=1MB=\n", nil},
		"a small plan on the earlier 2MB is moved to 1MB": {small,
			"max_parallel_workers_per_gather=0=" + guardAutoConf + "\njit=off=" + guardAutoConf + "\nhash_mem_multiplier=1=" + guardAutoConf + "\nwork_mem=2MB=" + guardAutoConf + "\n",
			[]string{"ALTER SYSTEM SET work_mem = '1MB';"}},
		"a small plan keeps the values someone else set": {small,
			"max_parallel_workers_per_gather=0=\njit=on=" + guardAutoConf + "\nhash_mem_multiplier=1=\nwork_mem=16MB=" + guardAutoConf + "\n", nil},
		"a small plan keeps a work_mem from the configuration file": {small,
			"max_parallel_workers_per_gather=0=\njit=off=\nhash_mem_multiplier=1=\nwork_mem=8MB=/var/lib/postgresql/data/postgresql.conf\n", nil},
		"a large plan keeps the values someone else set": {large,
			"max_parallel_workers_per_gather=2=\njit=on=" + guardAutoConf + "\nhash_mem_multiplier=2=\nwork_mem=16MB=" + guardAutoConf + "\n", nil},
		"a large plan takes back the 1MB": {large,
			"max_parallel_workers_per_gather=2=\njit=on=\nhash_mem_multiplier=2=\nwork_mem=1MB=" + guardAutoConf + "\n",
			[]string{"ALTER SYSTEM RESET work_mem;"}},
		"a large plan takes back only what the platform wrote": {large,
			"max_parallel_workers_per_gather=0=" + guardAutoConf + "\njit=off=\nhash_mem_multiplier=1=/etc/postgresql/postgresql.conf\nwork_mem=2MB=" + guardAutoConf + "\n",
			[]string{"ALTER SYSTEM RESET max_parallel_workers_per_gather;", "ALTER SYSTEM RESET work_mem;"}},
		"a large plan never guarded is left alone": {large, guardReadSmall, nil},
	} {
		t.Run(name, func(t *testing.T) { checkGuardPass(t, tc.tier, tc.current, tc.want) })
	}
}

// checkGuardPass runs one pass against a container that answers current, and
// checks it sent a read, and a write of exactly want (followed by a reload) when want is not nil.
func checkGuardPass(t *testing.T, tier config.TierConfig, current string, want []string) {
	t.Helper()
	docker := &guardExec{mockDockerClient: &mockDockerClient{}, answers: []string{current}}
	changed, err := NewDockerPostgreSQLProvisioner(docker).SetMemoryGuard(context.Background(), "ctr-1", tier)
	if err != nil || changed != (want != nil) {
		t.Fatalf("changed = %v, err = %v", changed, err)
	}
	wantScripts := 1
	if want != nil {
		wantScripts = 2
	}
	if len(docker.sent) != wantScripts {
		t.Fatalf("sent %q, want %d scripts", docker.sent, wantScripts)
	}
	for _, cmd := range docker.cmds {
		if !slices.Contains(cmd, psqlStopOnError) {
			t.Errorf("%q does not stop at the first error", cmd)
		}
	}
	if want == nil {
		return
	}
	if got := alterStatements(docker.sent[1]); !slices.Equal(got, want) {
		t.Errorf("statements = %q, want %q", got, want)
	}
	if !strings.Contains(docker.sent[1], "SELECT pg_reload_conf();\n") {
		t.Error("the new settings are not reloaded")
	}
}

func TestSetMemoryGuard_ReportsAFailedReadOrWrite(t *testing.T) {
	refused := errors.New("the container refused")
	for name, errs := range map[string][]error{"read": {refused}, "write": {nil, refused}} {
		t.Run(name, func(t *testing.T) {
			docker := &guardExec{mockDockerClient: &mockDockerClient{}, answers: []string{guardReadSmall}, errs: errs}
			changed, err := NewDockerPostgreSQLProvisioner(docker).SetMemoryGuard(context.Background(), "ctr-1", config.TierConfig{Memory: "512Mi"})
			if changed || !errors.Is(err, refused) {
				t.Fatalf("changed = %v, err = %v", changed, err)
			}
			if len(docker.sent) != len(errs) {
				t.Errorf("sent %d scripts, want %d", len(docker.sent), len(errs))
			}
		})
	}
}
