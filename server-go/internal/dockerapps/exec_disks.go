package dockerapps

import (
	"context"
	"slices"
	"strings"
	"time"
)

// sandboxGVisor is the runtime whose handling of the host's noexec mount flag is not verified here.
const sandboxGVisor = "runsc"

// The reasons an app is listed.
const (
	ReasonCreatedBeforeNoexec = "created before noexec"
	ReasonDiskUnreadable      = "disk could not be read"
	ReasonSandboxNotVerified  = "sandbox not verified"
)

// ExecDiskApp is an app whose running container still mounts its disk executable: it was made before
// disks were mounted noexec, and is replaced only when it is next made again (EXC-844).
type ExecDiskApp struct {
	ProjectID string
	AppID     string
	Reason    string
}

// ExecDiskScan is what the reconcile pass last found. An empty list means "none" only when a scan has
// succeeded (ScannedAt is set) and the latest one did too (Stale is false).
type ExecDiskScan struct {
	Apps      []ExecDiskApp
	ScannedAt time.Time
	// Stale: the latest scan failed, so Apps is from ScannedAt or from no scan at all.
	Stale bool
}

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
	if r.TracksExecDisks() {
		list, err := r.listApps(ctx)
		if err != nil {
			r.execDisksMu.Lock()
			r.execScan.Stale = true
			r.execDisksMu.Unlock()
			return err
		}
		for _, summary := range list {
			if !isUp(summary) || summary.Labels[labelDisk] == "" {
				continue
			}
			if reason := r.unprotectedReason(ctx, summary.Labels); reason != "" {
				found = append(found, ExecDiskApp{ProjectID: summary.Labels[labelProject], AppID: summary.Labels[labelApp], Reason: reason})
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
func (r *Runtime) TracksExecDisks() bool { return r.opts.DiskNoexec || r.opts.DiskRoot != "" }

// unprotectedReason is why a running app's disk can be run from, or "" when it cannot. With no marker
// it counts as not protected: on Podman a container without the noexec label, on Docker a volume not
// bound under the noexec root. A disk that cannot be read counts as not protected too.
func (r *Runtime) unprotectedReason(ctx context.Context, labels map[string]string) string {
	if r.opts.DiskNoexec {
		if r.diskNeedsNoexec(labels) {
			return ReasonCreatedBeforeNoexec
		}
		return ""
	}
	name := r.volumeName(labels[labelDisk])
	disk, err := r.engine.VolumeInspect(ctx, name)
	switch {
	case err != nil:
		return ReasonDiskUnreadable
	case disk.Options["type"] != "none" || disk.Options["o"] != "bind" || disk.Options["device"] != r.opts.DiskRoot+"/"+name:
		return ReasonCreatedBeforeNoexec
	case r.opts.SandboxRuntime == sandboxGVisor:
		return ReasonSandboxNotVerified
	}
	return ""
}
