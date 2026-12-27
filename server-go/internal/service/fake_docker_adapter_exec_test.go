package service

import (
	"context"
	"fmt"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/pgroles"
	"github.com/excalibase/provisioning-poc/internal/testutil/proxyexec"
)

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
	if strings.Contains(stdin, pgroles.RoleSQLDoneMarker) {
		return pgroles.RoleSQLDoneMarker, nil
	}
	if stdin == switchWALSQL && f.walName == "" {
		return segment + "\n", nil
	}
	if stdin == switchWALSQL {
		return f.walName + "\n", nil
	}
	if strings.Contains(stdin, "pg_ls_archive_statusdir") {
		return fmt.Sprintf("%d\n", f.walPending), nil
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
