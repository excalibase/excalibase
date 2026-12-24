package provisioner

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
)

// EXC-1207: every database container made is started logging the login of each line.
func TestNewContainersLogTheLogin(t *testing.T) {
	want := "log_line_prefix=" + SingleHostLogLinePrefix
	if !slices.Contains(PostgresCommand(config.TierConfig{}), want) {
		t.Errorf("postgres: %v", PostgresCommand(config.TierConfig{}))
	}
	if !strings.Contains(documentDBStartScript("owner", "app"), "-c '"+want+"'") {
		t.Error("documentdb starts without it")
	}
	if SingleHostLogLinePrefix != "%m [%p] %q%u " {
		t.Errorf("the log filter reads '<time> [pid] <login> LEVEL:', not %q", SingleHostLogLinePrefix)
	}
}

// A container made before gets it from a reload, and only where it differs.
func TestSetLogLinePrefixReloadsOnlyWhereItDiffers(t *testing.T) {
	old := &guardExec{mockDockerClient: &mockDockerClient{}, answers: []string{"%m [%p] \n", ""}}
	changed, err := NewDockerPostgreSQLProvisioner(old).SetLogLinePrefix(context.Background(), "ctr-1")
	if err != nil || !changed || len(old.sent) != 2 {
		t.Fatalf("changed=%v err=%v sent=%v", changed, err, old.sent)
	}
	if !strings.Contains(old.sent[1], "ALTER SYSTEM SET log_line_prefix = '%m [%p] %q%u ';") || !strings.Contains(old.sent[1], "pg_reload_conf()") {
		t.Errorf("sent %q", old.sent[1])
	}
	current := &guardExec{mockDockerClient: &mockDockerClient{}, answers: []string{SingleHostLogLinePrefix + "\n"}}
	changed, err = NewDockerPostgreSQLProvisioner(current).SetLogLinePrefix(context.Background(), "ctr-1")
	if err != nil || changed || len(current.sent) != 1 {
		t.Fatalf("changed=%v err=%v sent=%v", changed, err, current.sent)
	}
}

func TestSetLogLinePrefixReportsAFailedReadOrWrite(t *testing.T) {
	refused := errors.New("the container refused")
	for name, errs := range map[string][]error{"read": {refused}, "write": {nil, refused}} {
		docker := &guardExec{mockDockerClient: &mockDockerClient{}, answers: []string{"%m [%p] \n", ""}, errs: errs}
		changed, err := NewDockerPostgreSQLProvisioner(docker).SetLogLinePrefix(context.Background(), "ctr-1")
		if changed || !errors.Is(err, refused) {
			t.Errorf("%s: changed=%v err=%v", name, changed, err)
		}
	}
}
