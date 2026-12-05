package main

import (
	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/dockerapps"
	"github.com/excalibase/provisioning-poc/internal/handler"
)

// execDiskSource lists the apps whose running container still mounts its disk executable (EXC-844);
// nil where the runtime does not mount noexec, so the admin route is not mounted there.
func execDiskSource(runtime *dockerapps.Runtime) func() handler.ExecDiskScan {
	if runtime == nil || !runtime.TracksExecDisks() {
		return nil
	}
	return func() handler.ExecDiskScan {
		scan := runtime.ExecDiskScan()
		apps := make([]handler.ExecDiskApp, len(scan.Apps))
		for i, app := range scan.Apps {
			apps[i] = handler.ExecDiskApp{ProjectID: app.ProjectID, AppID: app.AppID, Reason: app.Reason}
		}
		return handler.ExecDiskScan{Apps: apps, ScannedAt: scan.ScannedAt, Stale: scan.Stale}
	}
}

// attentionHandler is the console's needs-attention lists, plus the apps on an executable disk where
// the runtime can tell.
func attentionHandler(reader adminconsole.AttentionReader, runtime *dockerapps.Runtime) *handler.AdminAttentionHandler {
	attention := handler.NewAdminAttentionHandler(adminconsole.NewAttention(reader))
	if source := execDiskSource(runtime); source != nil {
		attention.WithExecDisks(source)
	}
	return attention
}
