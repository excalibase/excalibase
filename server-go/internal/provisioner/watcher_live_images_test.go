package provisioner

import (
	"context"
	"reflect"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

func watcherPod(release, image string, phase corev1.PodPhase) corev1.Pod {
	return corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:   release + "-pod",
			Labels: map[string]string{WatcherComponentLabel: WatcherComponentValue, watcherInstanceLabel: release},
		},
		Spec:   corev1.PodSpec{Containers: []corev1.Container{{Name: "excalibase-watcher-go", Image: image}}},
		Status: corev1.PodStatus{Phase: phase},
	}
}

func TestLiveWatcherImagesSortsPodsByTheReleaseThatOwnsThem(t *testing.T) {
	pods := []corev1.Pod{
		watcherPod(watcherReleaseName, "repo/row:1", corev1.PodRunning),
		watcherPod(documentWatcherReleaseName, "repo/doc:2", corev1.PodPending),
	}
	got := LiveWatcherImages(pods)
	want := WatcherImages{Row: []string{"repo/row:1"}, Document: []string{"repo/doc:2"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestLiveWatcherImagesLeavesOutPodsThatAreNotServing(t *testing.T) {
	gone := watcherPod(watcherReleaseName, "repo/row:old", corev1.PodRunning)
	now := metav1.Now()
	gone.DeletionTimestamp = &now
	pods := []corev1.Pod{
		gone,
		watcherPod(watcherReleaseName, "repo/row:evicted", corev1.PodFailed),
		watcherPod(watcherReleaseName, "repo/row:done", corev1.PodSucceeded),
		watcherPod("some-other-release", "repo/other:1", corev1.PodRunning),
		{ObjectMeta: metav1.ObjectMeta{Name: "no-containers", Labels: map[string]string{watcherInstanceLabel: watcherReleaseName}}, Status: corev1.PodStatus{Phase: corev1.PodRunning}},
	}
	if got := LiveWatcherImages(pods); len(got.Row) != 0 || len(got.Document) != 0 {
		t.Fatalf("got %+v, want nothing", got)
	}
}

func TestStaleNamesTheKindsOnAnotherImage(t *testing.T) {
	want := WatcherImageWant{Row: "r:2", Document: "d:2"}
	cases := map[string]struct {
		live WatcherImages
		kind []string
	}{
		"current":       {WatcherImages{Row: []string{"r:2"}, Document: []string{"d:2"}}, nil},
		"row old":       {WatcherImages{Row: []string{"r:1"}, Document: []string{"d:2"}}, []string{"row"}},
		"document old":  {WatcherImages{Row: []string{"r:2"}, Document: []string{"d:1"}}, []string{"document"}},
		"both old":      {WatcherImages{Row: []string{"r:1"}, Document: []string{"d:1"}}, []string{"row", "document"}},
		"mid rollout":   {WatcherImages{Row: []string{"r:2", "r:1"}}, []string{"row"}},
		"none running":  {WatcherImages{}, nil},
		"docs only old": {WatcherImages{Document: []string{"d:1"}}, []string{"document"}},
	}
	for name, c := range cases {
		if got := c.live.Stale(want); !reflect.DeepEqual(got, c.kind) {
			t.Errorf("%s: got %v, want %v", name, got, c.kind)
		}
	}
	if got := (WatcherImages{Row: []string{"r:1"}, Document: []string{"d:1"}}).Stale(WatcherImageWant{}); got != nil {
		t.Errorf("with no image configured got %v", got)
	}
}

// The reconcile compares a pod's image with the configured reference as the
// chart renders it: the two must be the same string for every pin form, or
// every watcher would look stale (and be rolled again on every pass).
func TestTheRenderedWatcherImageIsTheConfiguredReference(t *testing.T) {
	for _, reference := range []string{pinnedWatcher, "excalibase/excalibase-watcher-go:main-352f9ba@sha256:6c07c9d93ef7aa", "localhost:5000/watcher:1.0.0"} {
		repository, tag, err := splitImageReference(reference)
		if err != nil {
			t.Fatal(err)
		}
		values := watcherValues(watcherSpecForTest(), repository, tag)
		image := values["image"].(map[string]interface{})
		if got := image["repository"].(string) + ":" + image["tag"].(string); got != reference {
			t.Errorf("chart renders %q for %q", got, reference)
		}
	}
}

// The release a roll applies carries the image now configured: a redeploy of
// an installed watcher upgrades it in place.
func TestRedeployingAWatcherAppliesTheNewImage(t *testing.T) {
	mock := k8s.NewMockClient()
	prov := NewPostgreSQLProvisioner(mock, "/charts/excalibase-watcher-go")
	prov.SetWatcherImage("excalibase/excalibase-watcher-go:main-old@sha256:aaa")
	if err := prov.DeployWatcher(context.Background(), watcherSpecForTest()); err != nil {
		t.Fatal(err)
	}
	prov.SetWatcherImage("excalibase/excalibase-watcher-go:main-new@sha256:bbb")
	if err := prov.DeployWatcher(context.Background(), watcherSpecForTest()); err != nil {
		t.Fatal(err)
	}
	spec := watcherSpecForTest()
	image := mock.HelmReleases[spec.Namespace+"/"+watcherReleaseName]["image"].(map[string]interface{})
	if image["tag"] != "main-new@sha256:bbb" {
		t.Errorf("release runs %v", image)
	}
}

// The pod the vendored chart renders is the one LiveWatcherImages reads: its
// release label and its first container's image are the configured reference.
func TestTheRenderedWatcherPodIsReadByItsReleaseAndImage(t *testing.T) {
	deployment := renderWatcherDeployment(t)
	pod := corev1.Pod{
		ObjectMeta: deployment.Spec.Template.ObjectMeta,
		Spec:       deployment.Spec.Template.Spec,
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
	}
	live := LiveWatcherImages([]corev1.Pod{pod})
	if !reflect.DeepEqual(live.Row, []string{pinnedWatcher}) || len(live.Document) != 0 {
		t.Fatalf("read %+v from the rendered pod, want the row watcher on %s", live, pinnedWatcher)
	}
}
