package warmpool

import (
	"context"
	"errors"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
)

const testVolume = "pvc-1234"

func boundClaim(volume string) *corev1.PersistentVolumeClaim {
	return &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: testClaim, Namespace: testNamespace},
		Spec:       corev1.PersistentVolumeClaimSpec{VolumeName: volume},
	}
}

func pinnedVolume(terms ...corev1.NodeSelectorTerm) *corev1.PersistentVolume {
	volume := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: testVolume}}
	if len(terms) > 0 {
		volume.Spec.NodeAffinity = &corev1.VolumeNodeAffinity{Required: &corev1.NodeSelector{NodeSelectorTerms: terms}}
	}
	return volume
}

func nodeTerm(key string, values ...string) corev1.NodeSelectorTerm {
	return corev1.NodeSelectorTerm{MatchExpressions: []corev1.NodeSelectorRequirement{
		{Key: key, Operator: corev1.NodeSelectorOpIn, Values: values},
	}}
}

func podOnClaim(name, claim string, phase corev1.PodPhase) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace},
		Spec: corev1.PodSpec{Volumes: []corev1.Volume{
			{Name: "scratch", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
			{Name: "pgdata", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claim}}},
		}},
		Status: corev1.PodStatus{Phase: phase},
	}
}

func inspectorWith(objects ...runtime.Object) *KubeDiskInspector {
	return NewKubeDiskInspector(fake.NewClientset(objects...))
}

func TestDiskNodeReadsTheOpenEBSPin(t *testing.T) {
	// Prod tenant volumes (local.csi.openebs.io) pin with openebs.io/nodename.
	inspector := inspectorWith(boundClaim(testVolume), pinnedVolume(nodeTerm("openebs.io/nodename", testNode)))
	node, err := inspector.DiskNode(context.Background(), testDisk)
	if err != nil || node != testNode {
		t.Fatalf("node %q, %v", node, err)
	}
}

func TestDiskNodeReadsTheHostnamePin(t *testing.T) {
	inspector := inspectorWith(boundClaim(testVolume), pinnedVolume(nodeTerm("kubernetes.io/hostname", testNode)))
	node, err := inspector.DiskNode(context.Background(), testDisk)
	if err != nil || node != testNode {
		t.Fatalf("node %q, %v", node, err)
	}
}

func TestDiskNodeRefusesADiskWithoutOneServer(t *testing.T) {
	cases := map[string][]runtime.Object{
		"unbound claim":    {boundClaim(""), pinnedVolume(nodeTerm("openebs.io/nodename", testNode))},
		"no node affinity": {boundClaim(testVolume), pinnedVolume()},
		"two servers":      {boundClaim(testVolume), pinnedVolume(nodeTerm("openebs.io/nodename", testNode, "node-b"))},
		"two terms":        {boundClaim(testVolume), pinnedVolume(nodeTerm("openebs.io/nodename", testNode), nodeTerm("openebs.io/nodename", "node-b"))},
		"unknown key":      {boundClaim(testVolume), pinnedVolume(nodeTerm("topology.kubernetes.io/zone", "z1"))},
		"keys disagree":    {boundClaim(testVolume), pinnedVolume(corev1.NodeSelectorTerm{MatchExpressions: []corev1.NodeSelectorRequirement{{Key: "openebs.io/nodename", Operator: corev1.NodeSelectorOpIn, Values: []string{testNode}}, {Key: "kubernetes.io/hostname", Operator: corev1.NodeSelectorOpIn, Values: []string{"node-b"}}}})},
		"not an In pin":    {boundClaim(testVolume), pinnedVolume(corev1.NodeSelectorTerm{MatchExpressions: []corev1.NodeSelectorRequirement{{Key: "openebs.io/nodename", Operator: corev1.NodeSelectorOpNotIn, Values: []string{testNode}}}})},
	}
	for name, objects := range cases {
		if node, err := inspectorWith(objects...).DiskNode(context.Background(), testDisk); !errors.Is(err, ErrNotLocal) {
			t.Errorf("%s: node %q, %v", name, node, err)
		}
	}
}

func TestDiskNodePassesAMissingClaimOn(t *testing.T) {
	if _, err := inspectorWith().DiskNode(context.Background(), testDisk); err == nil || errors.Is(err, ErrNotLocal) {
		t.Fatalf("got %v", err)
	}
}

func TestDiskPodsListsEveryPodStillHoldingTheClaim(t *testing.T) {
	terminating := podOnClaim("terminating", testClaim, corev1.PodRunning)
	now := metav1.Now()
	terminating.DeletionTimestamp = &now
	terminating.Finalizers = []string{"keep"}
	inspector := inspectorWith(
		podOnClaim(testPod, testClaim, corev1.PodRunning),
		podOnClaim("pending", testClaim, corev1.PodPending),
		terminating,
		podOnClaim("done", testClaim, corev1.PodSucceeded),
		podOnClaim("failed", testClaim, corev1.PodFailed),
		podOnClaim("other-claim", "proj-abc-postgres-2", corev1.PodRunning),
	)
	pods, err := inspector.DiskPods(context.Background(), testDisk)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(pods)
	if want := []string{"pending", testPod, "terminating"}; !slices.Equal(pods, want) {
		t.Fatalf("got %v, want %v", pods, want)
	}
}
