package k8s

import (
	"strconv"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
)

// EXC-1290: while an update runs, the old and the new provisioning both keep runtimes at their spec. The
// runtime carries the release that set it, so an older one of the same install leaves its images alone.

const runtimeReleaseAnnotation = "excalibase.io/runtime-release"

// ReleaseStamp is which release of which install a provisioning is. The zero value, or a part missing,
// means unknown: nothing is held back.
type ReleaseStamp struct {
	// Install names one installation: a new one, under the same namespace, has another.
	Install string
	// Revision grows with every update and rollback of that installation.
	Revision int
}

func (s ReleaseStamp) known() bool { return s.Install != "" && s.Revision > 0 }

func (s ReleaseStamp) String() string { return s.Install + "/" + strconv.Itoa(s.Revision) }

// newerThan reports whether dep was set by a later release of the same install.
func newerThan(dep *appsv1.Deployment, mine ReleaseStamp) bool {
	install, revision, ok := strings.Cut(dep.Annotations[runtimeReleaseAnnotation], "/")
	if !ok || !mine.known() || install != mine.Install {
		return false
	}
	stamped, err := strconv.Atoi(revision)
	return err == nil && stamped > mine.Revision
}

// stampRelease records mine on dep and reports whether that changed it.
func stampRelease(dep *appsv1.Deployment, mine ReleaseStamp) bool {
	if !mine.known() || newerThan(dep, mine) || dep.Annotations[runtimeReleaseAnnotation] == mine.String() {
		return false
	}
	if dep.Annotations == nil {
		dep.Annotations = map[string]string{}
	}
	dep.Annotations[runtimeReleaseAnnotation] = mine.String()
	return true
}
