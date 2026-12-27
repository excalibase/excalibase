package service

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/excalibase/provisioning-poc/internal/dbscript"
	"github.com/excalibase/provisioning-poc/internal/pgroles"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/testutil/proxyexec"
)

// fakeDockerClientForAdapter is a tiny mock for the Phase 1 docker
// restore path. Records the lifecycle calls + the bytes copied in.
type fakeDockerClientForAdapter struct {
	// onRemove runs while a container is being removed.
	onRemove func()
	fakeVolumes
	firewallMu   sync.Mutex
	firewallDown bool
	createdName  string
	createdImg   string
	createdEnv   map[string]string
	limits       provisioner.ContainerLimits
	started      bool
	healthy      bool
	copyDst      string
	copyBytes    int64
	copyCalls    int
	failOn       string // "create" | "copy" | "start" | "health"
	// execCode is what ExecInContainer reports; non-zero stands for a
	// postgres that has not finished recovery.
	execCode int
	// walArchive is the container's /walarchive; nil has none.
	walArchive map[string][]byte
	// neverArchived is a container with no archive directory at all.
	neverArchived bool
	execs         [][]string
	stdins        []string
	copyDsts      []string
	ports         map[string]string
	removed       []string
	// walName is the segment the database is writing.
	walName string
	// walPending is how many closed segments it has not archived.
	walPending int
}

func (f *fakeDockerClientForAdapter) ExecInContainer(_ context.Context, _ string, cmd []string) (int, error) {
	proxyexec.Check(cmd)
	f.execs = append(f.execs, cmd)
	if len(cmd) > 2 && cmd[0] == "rm" {
		for _, path := range cmd[3:] {
			delete(f.walArchive, strings.TrimPrefix(path, "/walarchive/"))
		}
	}
	return f.execCode, nil
}

func (f *fakeDockerClientForAdapter) ExecInContainerStdin(_ context.Context, _ string, cmd []string, stdin string) (string, error) {
	proxyexec.Check(cmd)
	f.execs = append(f.execs, cmd)
	f.stdins = append(f.stdins, stdin)
	if strings.HasPrefix(stdin, switchWALSQL) {
		return cmp.Or(f.walName, segment) + "\n" + dbscript.Done + "\n", nil
	}
	if strings.Contains(stdin, "pg_ls_archive_statusdir") {
		return fmt.Sprintf("%d\n%s\n", f.walPending, dbscript.Done), nil
	}
	if strings.Contains(stdin, pgroles.RoleSQLDoneMarker) {
		return pgroles.RoleSQLDoneMarker, nil
	}
	if strings.Contains(strings.Join(cmd, " "), "pg_walfile_name") {
		return f.walName + "\n", nil
	}
	if strings.Contains(strings.Join(cmd, " "), probeAuthTag) {
		return probeAnswer("f"), nil // the batched probe: excalibase_app reaches nothing, the schemas are clean
	}
	if strings.Contains(strings.Join(cmd, " "), "has_schema_privilege") {
		return "f\n", nil // the auth probe: excalibase_app reaches nothing there
	}
	return "", nil
}
