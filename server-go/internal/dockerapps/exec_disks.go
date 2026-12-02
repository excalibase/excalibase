package dockerapps

import (
	"context"
	"slices"
	"strings"
)

// ExecDiskApp is an app whose running container still mounts its disk executable: it was made before
// disks were mounted noexec, and is replaced only when it is next made again (EXC-844).
type ExecDiskApp struct {
	ProjectID string
	AppID     string
}

// ExecDiskApps is what the last reconcile pass found, in a stable order; empty when noexec is off here.
func (r *Runtime) ExecDiskApps() []ExecDiskApp {
	r.execDisksMu.Lock()
	defer r.execDisksMu.Unlock()
	return slices.Clone(r.execDisks)
}

// scanExecDisks records the apps with a running container whose disk mount is not noexec. A paused app
// is left out: its container is replaced at resume.
func (r *Runtime) scanExecDisks(ctx context.Context) error {
	var found []ExecDiskApp
	if r.opts.DiskNoexec {
		list, err := r.listApps(ctx)
		if err != nil {
			return err
		}
		for _, summary := range list {
			if isUp(summary) && r.diskNeedsNoexec(summary.Labels) {
				found = append(found, ExecDiskApp{ProjectID: summary.Labels[labelProject], AppID: summary.Labels[labelApp]})
			}
		}
	}
	slices.SortFunc(found, func(a, b ExecDiskApp) int {
		return strings.Compare(a.ProjectID+"/"+a.AppID, b.ProjectID+"/"+b.AppID)
	})
	found = slices.Compact(found)
	r.execDisksMu.Lock()
	r.execDisks = found
	r.execDisksMu.Unlock()
	return nil
}

// TracksExecDisks is whether this runtime mounts disks noexec, so a list of the ones that are not means something.
func (r *Runtime) TracksExecDisks() bool { return r.opts.DiskNoexec }
