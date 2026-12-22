package provisioner

import (
	corev1 "k8s.io/api/core/v1"
)

// watcherInstanceLabel is the label the watcher chart gives its pods with the
// name of the Helm release that owns them: the row watcher's release and the
// document watcher's are told apart by it.
const watcherInstanceLabel = "app.kubernetes.io/instance"

// WatcherImageWant is the image each kind of tenant watcher should run
// (WATCHER_IMAGE, DOCUMENTDB_WATCHER_IMAGE); empty means none is configured.
type WatcherImageWant struct{ Row, Document string }

// WatcherImages are the images a project's live watchers run, by kind.
type WatcherImages struct{ Row, Document []string }

// LiveWatcherImages reads the image of every watcher pod that is, or is about
// to be, serving. A pod that is terminating or has ended says nothing about
// what the watcher runs: during a rollout the old pod is still listed for a
// moment after the new one is ready.
func LiveWatcherImages(pods []corev1.Pod) WatcherImages {
	var live WatcherImages
	for _, pod := range pods {
		if pod.DeletionTimestamp != nil || len(pod.Spec.Containers) == 0 ||
			(pod.Status.Phase != corev1.PodRunning && pod.Status.Phase != corev1.PodPending) {
			continue
		}
		image := pod.Spec.Containers[0].Image
		switch pod.Labels[watcherInstanceLabel] {
		case watcherReleaseName:
			live.Row = append(live.Row, image)
		case documentWatcherReleaseName:
			live.Document = append(live.Document, image)
		}
	}
	return live
}

// Stale lists the kinds whose live watchers run another image than want: a
// kind with nothing running, or with no image configured, is not stale.
func (live WatcherImages) Stale(want WatcherImageWant) []string {
	var kinds []string
	if differs(live.Row, want.Row) {
		kinds = append(kinds, "row")
	}
	if differs(live.Document, want.Document) {
		kinds = append(kinds, "document")
	}
	return kinds
}

func differs(running []string, want string) bool {
	if want == "" {
		return false
	}
	for _, image := range running {
		if image != want {
			return true
		}
	}
	return false
}
