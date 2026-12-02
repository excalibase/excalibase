package dockerapps

import (
	"context"
	"slices"
	"strings"
	"time"
)

// ExecDiskApp is an app whose running container still mounts its disk executable: it was made before
// disks were mounted noexec, and is replaced only when it is next made again (EXC-844).
type ExecDiskApp struct {
	ProjectID string
	AppID     string
}

// ExecDiskScan is what the reconcile pass last found. An empty list means "none" only when a scan has
// succeeded (ScannedAt is set) and the latest one did too (Stale is false).
type ExecDiskScan struct {
	Apps      []ExecDiskApp
	ScannedAt time.Time
	// Stale: the latest scan failed, so Apps is from ScannedAt or from no scan at all.
	Stale bool
}

// ExecDiskApps is what the last successful scan found, in a stable order; empty when noexec is off here.
func (r *Runtime) ExecDiskApps() []ExecDiskApp { return r.ExecDiskScan().Apps }

// ExecDiskScan is the last scan with its time and whether the latest attempt failed.
func (r *Runtime) ExecDiskScan() ExecDiskScan {
	r.execDisksMu.Lock()
	defer r.execDisksMu.Unlock()
	scan := r.execScan
	scan.Apps = slices.Clone(scan.Apps)
	return scan
}

// scanExecDisks records the apps with a running container whose disk mount is not noexec. A paused app
// is left out: its container is replaced at resume.
func (r *Runtime) scanExecDisks(ctx context.Context) error {
	var found []ExecDiskApp
	if r.opts.DiskNoexec {
		list, err := r.listApps(ctx)
		if err != nil {
			r.execDisksMu.Lock()
			r.execScan.Stale = true
			r.execDisksMu.Unlock()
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
	r.execScan = ExecDiskScan{Apps: found, ScannedAt: time.Now()}
	r.execDisksMu.Unlock()
	return nil
}

// TracksExecDisks is whether this runtime mounts disks noexec, so a list of the ones that are not means something.
func (r *Runtime) TracksExecDisks() bool { return r.opts.DiskNoexec }
